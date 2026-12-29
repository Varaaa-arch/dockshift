package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

const encryptionVersion = "v1:"

var ErrInvalidCiphertext = errors.New(
	"invalid or unsupported ciphertext",
)

type Encryptor struct {
	aead cipher.AEAD
}

func NewEncryptor(encodedKey string) (*Encryptor, error) {
	key, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil {
		return nil, fmt.Errorf("decode encryption key: %w", err)
	}

	if len(key) != 32 {
		return nil, errors.New(
			"encryption key must be 32 bytes",
		)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create AES cipher: %w", err)
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create GCM: %w", err)
	}

	return &Encryptor{
		aead: aead,
	}, nil
}

func (e *Encryptor) Encrypt(plaintext string) (string, error) {
	nonce := make([]byte, e.aead.NonceSize())

	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}

	data := e.aead.Seal(
		nonce,
		nonce,
		[]byte(plaintext),
		[]byte(encryptionVersion),
	)

	return encryptionVersion +
		base64.StdEncoding.EncodeToString(data), nil
}

func (e *Encryptor) Decrypt(value string) (string, error) {
	if !strings.HasPrefix(value, encryptionVersion) {
		return "", ErrInvalidCiphertext
	}

	encoded := strings.TrimPrefix(value, encryptionVersion)

	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", ErrInvalidCiphertext
	}

	if len(data) < e.aead.NonceSize()+e.aead.Overhead() {
		return "", ErrInvalidCiphertext
	}

	nonce := data[:e.aead.NonceSize()]
	ciphertext := data[e.aead.NonceSize():]

	plaintext, err := e.aead.Open(
		nil,
		nonce,
		ciphertext,
		[]byte(encryptionVersion),
	)
	if err != nil {
		return "", ErrInvalidCiphertext
	}

	return string(plaintext), nil
}
