package caddy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

var (
	ErrInvalidRoute   = errors.New("invalid caddy route")
	ErrRouteNotFound  = errors.New("caddy route not found")
	ErrConfigConflict = errors.New("caddy config conflict")
)

// DesiredRoute is the DockShift-managed route desired state.
type DesiredRoute struct {
	// ID is the stable Caddy @id for the managed route.
	ID string
	// ServerName is the Caddy HTTP server name under apps.http.servers.
	ServerName string
	// Host is the domain matcher (optional but usually set).
	Host string
	// UpstreamDial is host:port for the reverse_proxy upstream.
	UpstreamDial string
}

func (r DesiredRoute) Validate() error {
	if strings.TrimSpace(r.ID) == "" {
		return fmt.Errorf("%w: id is required", ErrInvalidRoute)
	}
	if strings.TrimSpace(r.ServerName) == "" {
		return fmt.Errorf("%w: server name is required", ErrInvalidRoute)
	}
	if strings.TrimSpace(r.UpstreamDial) == "" {
		return fmt.Errorf("%w: upstream dial is required", ErrInvalidRoute)
	}
	host, port, err := net.SplitHostPort(r.UpstreamDial)
	if err != nil {
		return fmt.Errorf("%w: upstream dial must be host:port", ErrInvalidRoute)
	}
	if strings.TrimSpace(host) == "" {
		return fmt.Errorf("%w: upstream host is required", ErrInvalidRoute)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("%w: upstream port must be valid", ErrInvalidRoute)
	}
	if strings.TrimSpace(r.Host) == "" {
		return fmt.Errorf("%w: host is required", ErrInvalidRoute)
	}
	if strings.ContainsAny(r.Host, " \t\r\n/") {
		return fmt.Errorf("%w: host is invalid", ErrInvalidRoute)
	}
	return nil
}

func (r DesiredRoute) routeJSON() map[string]any {
	route := map[string]any{
		"@id": r.ID,
		"handle": []any{
			map[string]any{
				"handler": "reverse_proxy",
				"upstreams": []any{
					map[string]any{"dial": r.UpstreamDial},
				},
			},
		},
	}
	if strings.TrimSpace(r.Host) != "" {
		route["match"] = []any{
			map[string]any{"host": []any{r.Host}},
		}
	}
	return route
}

// RouteManager manages DockShift-owned Caddy routes by @id.
type RouteManager struct {
	client *Client
}

func NewRouteManager(client *Client) (*RouteManager, error) {
	if client == nil {
		return nil, ErrInvalidConfig
	}
	return &RouteManager{client: client}, nil
}

func (m *RouteManager) EnsureRoute(ctx context.Context, desired DesiredRoute) error {
	if m == nil || m.client == nil {
		return ErrInvalidConfig
	}
	if err := desired.Validate(); err != nil {
		return err
	}

	// Read existing route by @id.
	existing, err := m.client.GetConfig(ctx, "/id/"+urlPathEscape(desired.ID))
	if err == nil {
		// Exists: replace only this route object by @id.
		if routeEquivalent(existing, desired) {
			return nil // idempotent
		}
		if _, err := m.client.PatchConfig(ctx, "/id/"+urlPathEscape(desired.ID), desired.routeJSON()); err != nil {
			return err
		}
		return m.verify(ctx, desired)
	}
	if !isNotFoundErr(err) {
		return err
	}

	// Route not found. Ensure server routes path exists and append.
	routesPath := fmt.Sprintf("/config/apps/http/servers/%s/routes", urlPathEscape(desired.ServerName))
	routesRaw, err := m.client.GetConfig(ctx, routesPath)
	if err != nil {
		if isNotFoundErr(err) {
			return fmt.Errorf("%w: server %q routes not found", ErrRouteNotFound, desired.ServerName)
		}
		return err
	}
	var routes []json.RawMessage
	if err := json.Unmarshal(routesRaw, &routes); err != nil {
		return fmt.Errorf("%w: parse routes: %v", ErrUnexpectedResponse, err)
	}
	// Check duplicate by @id in routes list.
	for _, raw := range routes {
		id := extractID(raw)
		if id == desired.ID {
			// Found in list but /id/ lookup missed? Replace by index not safe; use id path.
			if _, err := m.client.PatchConfig(ctx, "/id/"+urlPathEscape(desired.ID), desired.routeJSON()); err != nil {
				return err
			}
			return m.verify(ctx, desired)
		}
	}

	if _, err := m.client.PostConfig(ctx, routesPath, desired.routeJSON()); err != nil {
		return err
	}
	return m.verify(ctx, desired)
}

func (m *RouteManager) GetRoute(ctx context.Context, id string) (json.RawMessage, error) {
	if m == nil || m.client == nil {
		return nil, ErrInvalidConfig
	}
	if strings.TrimSpace(id) == "" {
		return nil, fmt.Errorf("%w: id is required", ErrInvalidRoute)
	}
	return m.client.GetConfig(ctx, "/id/"+urlPathEscape(id))
}

func (m *RouteManager) verify(ctx context.Context, desired DesiredRoute) error {
	actual, err := m.GetRoute(ctx, desired.ID)
	if err != nil {
		return fmt.Errorf("verify route: %w", err)
	}
	if !routeEquivalent(actual, desired) {
		return fmt.Errorf("%w: route %q does not match desired upstream/host after apply", ErrConfigConflict, desired.ID)
	}
	return nil
}

func routeEquivalent(actual json.RawMessage, desired DesiredRoute) bool {
	var obj map[string]any
	if err := json.Unmarshal(actual, &obj); err != nil {
		return false
	}
	if extractString(obj["@id"]) != desired.ID {
		return false
	}
	// check host matcher
	hosts := extractHosts(obj)
	if len(hosts) != 1 || hosts[0] != desired.Host {
		// allow missing host only if desired host empty (we require it)
		return false
	}
	dials := extractDials(obj)
	return len(dials) == 1 && dials[0] == desired.UpstreamDial
}

func extractID(raw json.RawMessage) string {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return ""
	}
	return extractString(obj["@id"])
}

func extractString(v any) string {
	s, _ := v.(string)
	return s
}

func extractHosts(route map[string]any) []string {
	match, _ := route["match"].([]any)
	var hosts []string
	for _, m := range match {
		mo, _ := m.(map[string]any)
		hs, _ := mo["host"].([]any)
		for _, h := range hs {
			if s, ok := h.(string); ok {
				hosts = append(hosts, s)
			}
		}
	}
	return hosts
}

func extractDials(route map[string]any) []string {
	handle, _ := route["handle"].([]any)
	var dials []string
	for _, h := range handle {
		ho, _ := h.(map[string]any)
		if extractString(ho["handler"]) != "reverse_proxy" {
			continue
		}
		ups, _ := ho["upstreams"].([]any)
		for _, u := range ups {
			uo, _ := u.(map[string]any)
			if d := extractString(uo["dial"]); d != "" {
				dials = append(dials, d)
			}
		}
	}
	return dials
}

func isNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "status 404") || strings.Contains(msg, "not found")
}

func urlPathEscape(s string) string {
	// minimal escaping for path segments; preserve simple ids
	return strings.ReplaceAll(urlQueryEscape(s), "+", "%20")
}

func urlQueryEscape(s string) string {
	// avoid importing net/url again in this file; simple safe escape
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

type RouteStatus struct {
	Exists          bool
	Matches         bool
	ActualUpstreams []string
	ActualHosts     []string
}

func (m *RouteManager) CheckRoute(ctx context.Context, desired DesiredRoute) (RouteStatus, error) {
	if m == nil || m.client == nil {
		return RouteStatus{}, ErrInvalidConfig
	}
	if err := desired.Validate(); err != nil {
		return RouteStatus{}, err
	}
	actual, err := m.GetRoute(ctx, desired.ID)
	if err != nil {
		if isNotFoundErr(err) {
			return RouteStatus{Exists: false}, nil
		}
		return RouteStatus{}, err
	}
	var obj map[string]any
	if err := json.Unmarshal(actual, &obj); err != nil {
		return RouteStatus{Exists: true}, fmt.Errorf("%w: parse route: %v", ErrUnexpectedResponse, err)
	}
	ups := extractDials(obj)
	hosts := extractHosts(obj)
	return RouteStatus{Exists: true, Matches: routeEquivalent(actual, desired), ActualUpstreams: ups, ActualHosts: hosts}, nil
}
