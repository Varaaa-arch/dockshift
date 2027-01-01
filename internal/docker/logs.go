package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/moby/moby/client"
)

const (
	DefaultMaxLogBytes = 1 << 20 // 1 MiB per stream
	MaxLogBytes        = 8 << 20 // hard upper bound per stream

	logCopyBufferSize   = 32 * 1024
	maxSystemErrorBytes = 4 * 1024
)

// ContainerLogsRequest controls bounded log retrieval. If neither
// ShowStdout nor ShowStderr is set, both streams are returned. Tail is
// empty/"all" or a non-negative decimal line count. MaxBytes applies to
// ContainerLogs and defaults to DefaultMaxLogBytes per stream.
type ContainerLogsRequest struct {
	ContainerID string
	ShowStdout  bool
	ShowStderr  bool
	Tail        string
	Timestamps  bool
	Follow      bool
	MaxBytes    int64
}

// ContainerLogsResult contains bounded stdout/stderr log data. Timestamps
// requested from Docker are preserved inside the line text.
type ContainerLogsResult struct {
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
}

// ContainerLogs reads up to MaxBytes per stream into bounded memory and
// returns stdout/stderr separately. The Docker response stream is always
// closed and context cancellation stops reading.
func (a *Adapter) ContainerLogs(
	ctx context.Context,
	request ContainerLogsRequest,
) (ContainerLogsResult, error) {
	const operation = "logs"

	prepared, err := prepareLogsRequest(operation, request)
	if err != nil {
		return ContainerLogsResult{}, err
	}

	if err := a.ready(operation); err != nil {
		return ContainerLogsResult{}, err
	}

	stdout := &boundedBuffer{limit: prepared.maxBytes}
	stderr := &boundedBuffer{limit: prepared.maxBytes}

	if err := a.StreamContainerLogs(ctx, request, stdout, stderr); err != nil {
		return ContainerLogsResult{}, err
	}

	return ContainerLogsResult{
		Stdout:          stdout.String(),
		Stderr:          stderr.String(),
		StdoutTruncated: stdout.truncated,
		StderrTruncated: stderr.truncated,
	}, nil
}

// StreamContainerLogs streams stdout/stderr to the supplied writers with
// constant-size internal buffers. Nil writers discard that stream. The
// Docker response stream is always closed, including on cancellation.
func (a *Adapter) StreamContainerLogs(
	ctx context.Context,
	request ContainerLogsRequest,
	stdout io.Writer,
	stderr io.Writer,
) error {
	const operation = "logs"

	if err := a.ready(operation); err != nil {
		return err
	}
	prepared, err := prepareLogsRequest(operation, request)
	if err != nil {
		return err
	}

	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	opCtx, cancel := a.operationContext(ctx, a.cfg.RequestTimeout)
	defer cancel()

	info, err := a.inspectOwned(opCtx, operation, request.ContainerID)
	if err != nil {
		return err
	}

	stream, err := a.engine.ContainerLogs(opCtx, containerTarget(info, request.ContainerID), client.ContainerLogsOptions{
		ShowStdout: prepared.showStdout,
		ShowStderr: prepared.showStderr,
		Tail:       prepared.tail,
		Timestamps: request.Timestamps,
		Follow:     request.Follow,
	})
	if err != nil {
		return classifyError(opCtx, operation, ErrContainerLogsFailed, err)
	}
	if stream == nil {
		return newError(
			operation,
			ErrContainerLogsFailed,
			errors.New("docker daemon returned an empty log stream"),
		)
	}

	// Mirror the SDK behavior for injected streams: closing on context
	// cancellation unblocks a Read waiting on the daemon response. Use a
	// once-guarded close so cancellation and normal completion cannot race.
	var closeOnce sync.Once
	var closeErr error
	closeStream := func() error {
		closeOnce.Do(func() {
			closeErr = stream.Close()
		})
		return closeErr
	}
	stopCancel := context.AfterFunc(opCtx, func() {
		_ = closeStream()
	})
	defer stopCancel()

	var copyErr error
	if info.tty {
		copyErr = copyLogStream(opCtx, stream, stdout)
	} else {
		copyErr = copyMultiplexedLogs(
			opCtx,
			stream,
			prepared.showStdout,
			prepared.showStderr,
			stdout,
			stderr,
		)
	}

	stopCancel()
	streamCloseErr := closeStream()

	if copyErr != nil {
		return classifyError(opCtx, operation, ErrContainerLogsFailed, copyErr)
	}
	if streamCloseErr != nil {
		return classifyError(opCtx, operation, ErrContainerLogsFailed, streamCloseErr)
	}
	return nil
}

type preparedLogs struct {
	showStdout bool
	showStderr bool
	tail       string
	maxBytes   int64
}

func prepareLogsRequest(operation string, request ContainerLogsRequest) (preparedLogs, error) {
	if err := validateContainerRef(request.ContainerID); err != nil {
		return preparedLogs{}, invalidRequest(operation, "%s", err.Error())
	}

	showStdout := request.ShowStdout
	showStderr := request.ShowStderr
	if !showStdout && !showStderr {
		showStdout = true
		showStderr = true
	}

	tail := request.Tail
	if tail != "" && tail != "all" {
		if len(tail) > 10 || !isDecimalDigits(tail) {
			return preparedLogs{}, invalidRequest(
				operation,
				"tail must be \"all\" or a non-negative integer",
			)
		}
	}

	maxBytes := request.MaxBytes
	if maxBytes == 0 {
		maxBytes = DefaultMaxLogBytes
	}
	if maxBytes < 0 {
		return preparedLogs{}, invalidRequest(operation, "max_bytes must not be negative")
	}
	if maxBytes > MaxLogBytes {
		return preparedLogs{}, invalidRequest(
			operation,
			"max_bytes must not exceed %d",
			MaxLogBytes,
		)
	}

	return preparedLogs{
		showStdout: showStdout,
		showStderr: showStderr,
		tail:       tail,
		maxBytes:   maxBytes,
	}, nil
}

func copyMultiplexedLogs(
	ctx context.Context,
	source io.Reader,
	showStdout bool,
	showStderr bool,
	stdout io.Writer,
	stderr io.Writer,
) error {
	header := make([]byte, 8)
	buffer := make([]byte, logCopyBufferSize)

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		_, err := io.ReadFull(source, header)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return errors.New("truncated docker log frame header")
			}
			return err
		}

		frameSize := int64(binary.BigEndian.Uint32(header[4:8]))
		streamType := header[0]

		switch streamType {
		case 0, 1:
			if err := copyLogFrame(ctx, source, frameSize, stdout, showStdout, buffer); err != nil {
				return err
			}
		case 2:
			if err := copyLogFrame(ctx, source, frameSize, stderr, showStderr, buffer); err != nil {
				return err
			}
		case 3:
			message, err := readLimitedFrame(source, frameSize, maxSystemErrorBytes)
			if err != nil {
				return err
			}
			if len(message) > maxSystemErrorBytes {
				message = append(message[:maxSystemErrorBytes], []byte("...")...)
			}
			return fmt.Errorf("daemon log stream error: %s", strings.TrimSpace(string(message)))
		default:
			return fmt.Errorf("unrecognized docker log stream type %d", streamType)
		}
	}
}

func copyLogFrame(
	ctx context.Context,
	source io.Reader,
	frameSize int64,
	destination io.Writer,
	enabled bool,
	buffer []byte,
) error {
	remaining := frameSize
	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}

		chunk := int64(len(buffer))
		if remaining < chunk {
			chunk = remaining
		}

		n, err := source.Read(buffer[:chunk])
		if n > 0 {
			remaining -= int64(n)
			if enabled {
				if writeErr := writeAll(destination, buffer[:n]); writeErr != nil {
					return writeErr
				}
			}
		}
		if remaining == 0 {
			return nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return errors.New("truncated docker log frame")
			}
			return err
		}
		if n == 0 {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return io.ErrNoProgress
		}
	}
	return nil
}

// copyLogStream copies raw TTY output with a fixed buffer. streamType 0
// is used for raw bytes. For raw TTY logs only stdout is meaningful.
func copyLogStream(
	ctx context.Context,
	source io.Reader,
	destination io.Writer,
) error {
	buffer := make([]byte, logCopyBufferSize)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := source.Read(buffer)
		if n > 0 {
			if writeErr := writeAll(destination, buffer[:n]); writeErr != nil {
				return writeErr
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if n == 0 {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return io.ErrNoProgress
		}
	}
}

func readLimitedFrame(source io.Reader, frameSize int64, limit int) ([]byte, error) {
	toRead := frameSize
	if toRead > int64(limit+1) {
		toRead = int64(limit + 1)
	}
	data := make([]byte, toRead)
	if _, err := io.ReadFull(source, data); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errors.New("truncated docker log frame")
		}
		return nil, err
	}

	remaining := frameSize - toRead
	buffer := make([]byte, logCopyBufferSize)
	for remaining > 0 {
		chunk := int64(len(buffer))
		if remaining < chunk {
			chunk = remaining
		}
		n, err := source.Read(buffer[:chunk])
		remaining -= int64(n)
		if remaining == 0 {
			return data, nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, errors.New("truncated docker log frame")
			}
			return nil, err
		}
		if n == 0 {
			return nil, io.ErrNoProgress
		}
	}
	return data, nil
}

func writeAll(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := writer.Write(data)
		if n > 0 {
			data = data[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

type boundedBuffer struct {
	buf       bytes.Buffer
	limit     int64
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	original := len(p)
	remaining := b.limit - int64(b.buf.Len())
	if remaining <= 0 {
		if original > 0 {
			b.truncated = true
		}
		return original, nil
	}
	if int64(len(p)) > remaining {
		p = p[:remaining]
		b.truncated = true
	}
	_, _ = b.buf.Write(p)
	return original, nil
}

func (b *boundedBuffer) String() string {
	return b.buf.String()
}
