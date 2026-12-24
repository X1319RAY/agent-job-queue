package mcpgw

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"mime"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

const protocol = "2025-11-25"

type object = map[string]any

// Authenticate validates a bearer on every POST and returns participant,
// stable OAuth subject (including client binding), and granted scopes.
// An empty participant or subject denies access.
type Authenticate func(context.Context, string) (string, string, []string)

type endpoint struct {
	g            *Gateway
	authenticate Authenticate
	key          [32]byte
}

func (g *Gateway) Handler(check Authenticate) http.Handler {
	h := &endpoint{g: g, authenticate: check}
	rand.Read(h.key[:])
	return h
}

// Bind an opaque random nonce to both identities without storing sessions.
func (h *endpoint) session(name, subject string, nonce []byte) []byte {
	mac := hmac.New(sha256.New, h.key[:])
	identity, _ := json.Marshal([]string{name, subject})
	mac.Write(identity)
	mac.Write(nonce)
	return mac.Sum(nonce)
}

func (h *endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" {
		w.WriteHeader(404)
		return
	}
	status, data := h.handle(w, r)
	log.Printf("route=/mcp status=%d request_id=%s", status, uuid.NewString())
	if data != nil {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	if data != nil {
		json.NewEncoder(w).Encode(data)
	}
}

func rpcError(id json.RawMessage, code int, message string) object {
	return object{"jsonrpc": "2.0", "id": id, "error": object{"code": code, "message": message}}
}

func (h *endpoint) handle(w http.ResponseWriter, r *http.Request) (int, object) {
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		return 405, nil
	}
	if o := r.Header.Values("Origin"); len(o) > 0 && (len(o) != 1 || o[0] == "" || !slices.Contains(h.g.cfg.Origins, o[0])) {
		return 403, nil
	}
	versions := r.Header.Values("MCP-Protocol-Version")
	if len(versions) > 0 && (len(versions) != 1 || versions[0] != protocol) {
		return 400, nil
	}
	var name, subject string
	var scopes []string
	scheme, bearer, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if h.authenticate != nil && len(r.Header.Values("Authorization")) == 1 && strings.EqualFold(scheme, "Bearer") && bearer != "" && !strings.ContainsAny(bearer, " \t,") {
		name, subject, scopes = h.authenticate(r.Context(), bearer)
	}
	a := h.g.clients[name]
	if a == nil || subject == "" || a.Disabled {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+strings.TrimSuffix(h.g.cfg.PublicURL, "/")+`/.well-known/oauth-protected-resource/mcp"`)
		return 401, nil
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		return 415, nil
	}
	body, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
	if e != nil {
		return 413, nil
	}
	if !utf8.Valid(body) || !json.Valid(body) {
		return 200, rpcError(nil, -32700, "Parse error")
	}
	var m struct {
		Version               string `json:"jsonrpc"`
		ID                    json.RawMessage
		Method                *string
		Params, Result, Error json.RawMessage
	}
	invalid := rpcError(nil, -32600, "Invalid Request")
	if !decode(body, &m) || m.Version != "2.0" {
		return 200, invalid
	}
	id := m.ID
	if id != nil && id[0] != '"' && !strings.ContainsRune("-0123456789", rune(id[0])) {
		return 200, invalid
	}
	sessions := r.Header.Values("Mcp-Session-Id")
	initial := m.Method != nil && *m.Method == "initialize"
	if initial {
		if len(sessions) != 0 || id == nil {
			return 400, nil
		}
	} else {
		if len(versions) == 0 || len(sessions) == 0 {
			return 400, nil
		}
		b, err := base64.RawURLEncoding.Strict().DecodeString(sessions[0])
		if len(sessions) != 1 || err != nil || len(b) != 48 || !hmac.Equal(b, h.session(name, subject, b[:16:16])) {
			return 404, nil
		}
	}
	if m.Method == nil {
		if id == nil || m.Params != nil || (m.Result == nil) == (m.Error == nil) {
			return 200, invalid
		}
		return 202, nil
	}
	if m.Result != nil || m.Error != nil || *m.Method == "" {
		return 200, invalid
	}
	if id == nil {
		return 202, nil
	}
	bad := rpcError(id, -32602, "Invalid params")
	if m.Params != nil && m.Params[0] != '{' {
		return 200, bad
	}
	var value any
	switch *m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string
			Capabilities    object
			ClientInfo      struct{ Name, Version string }
		}
		if json.Unmarshal(m.Params, &p) != nil || p.ProtocolVersion == "" || p.Capabilities == nil || p.ClientInfo.Name == "" || p.ClientInfo.Version == "" {
			return 200, bad
		}
		nonce := make([]byte, 16)
		rand.Read(nonce)
		w.Header().Set("Mcp-Session-Id", base64.RawURLEncoding.EncodeToString(h.session(name, subject, nonce)))
		value = object{"protocolVersion": protocol, "capabilities": object{"tools": object{}}, "serverInfo": object{"name": "ajq", "version": "1"}}
	case "ping":
		value = object{}
	case "tools/list":
		value = object{"tools": catalog}
	case "tools/call":
		var p struct {
			Name      string
			Arguments json.RawMessage
			Meta      object `json:"_meta"`
		}
		if !decode(m.Params, &p) {
			return 200, bad
		}
		idx := slices.IndexFunc(catalog, func(t tool) bool { return t.Name == p.Name })
		if idx < 0 {
			return 200, bad
		}
		scope := catalog[idx].scope
		if !slices.Contains(scopes, scope) || !slices.Contains(a.Scopes, scope) {
			w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+scope+`"`)
			return 403, nil
		}
		if p.Arguments == nil {
			p.Arguments = json.RawMessage("{}")
		}
		value = h.g.Call(r.Context(), name, p.Name, p.Arguments)
	default:
		return 200, rpcError(id, -32601, "Method not found")
	}
	return 200, object{"jsonrpc": "2.0", "id": id, "result": value}
}
