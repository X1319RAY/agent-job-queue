package mcpgw

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"time"
)

const oauthSchema = `
CREATE TABLE IF NOT EXISTS oauth_clients(
 id TEXT PRIMARY KEY, uri TEXT NOT NULL, secret TEXT NOT NULL, owner TEXT NOT NULL DEFAULT '',
 pending_until INTEGER NOT NULL, connect TEXT, connect_until INTEGER);
CREATE TABLE IF NOT EXISTS grants(
 family TEXT PRIMARY KEY, client TEXT NOT NULL, owner TEXT NOT NULL, resource TEXT NOT NULL,
 scope TEXT NOT NULL, challenge TEXT NOT NULL, code TEXT UNIQUE, access TEXT UNIQUE,
 access_until INTEGER, refresh TEXT UNIQUE, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS spent(hash TEXT PRIMARY KEY, family TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS spent_family ON spent(family);
CREATE TRIGGER IF NOT EXISTS forget_family AFTER DELETE ON grants BEGIN
 DELETE FROM spent WHERE family=OLD.family;
END;`

func digest(s string) string {
	d := sha256.Sum256([]byte(s))
	return base64.RawURLEncoding.EncodeToString(d[:])
}
func opaque() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (g *Gateway) cleanupOAuth(now time.Time) error {
	for _, q := range []string{
		"DELETE FROM grants WHERE expires<=?",
		"UPDATE grants SET access=NULL WHERE access_until<=? AND access IS NOT NULL",
		"DELETE FROM oauth_clients WHERE owner='' AND pending_until<=?",
		"UPDATE oauth_clients SET connect=NULL WHERE connect_until<=? AND connect IS NOT NULL",
	} {
		if _, err := g.db.Exec(q, now.Unix()); err != nil {
			return err
		}
	}
	return nil
}

var errGrant = errors.New("invalid OAuth grant")

func (g *Gateway) register(uri string, confidential bool) (string, string, error) {
	return g.registerOwned(uri, confidential, "")
}
func (g *Gateway) registerOwned(uri string, confidential bool, owner string) (string, string, error) {
	mode, secret, hash := "dcr", "", ""
	if confidential {
		mode = "preregistered"
		secret = opaque()
		hash = digest(secret)
	}
	allowed := g.cfg.anyRedirect(uri)
	if owner != "" {
		allowed = slices.Contains(g.cfg.redirects(owner), uri)
	}
	if !slices.Contains(g.cfg.Registration, mode) || !allowed {
		return "", "", errGrant
	}
	id := opaque()
	r, e := g.db.Exec(`INSERT INTO oauth_clients(id,uri,secret,pending_until,owner)
 SELECT ?,?,?,?,? WHERE (SELECT count(*) FROM oauth_clients)<1024`, id, uri, hash, time.Now().Unix()+86400, owner)
	if e != nil {
		return "", "", e
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return "", "", errGrant
	}
	return id, secret, nil
}

// RegisterClient is for local provisioning only. The caller must write both values to a private file.
func (g *Gateway) RegisterClient(uri string) (string, string, error) { return g.register(uri, true) }

// ConnectionCode binds a locally reviewed registration to exactly one participant.
func (g *Gateway) ConnectionCode(owner, id string) (string, error) {
	if !g.enabled(owner, "") {
		return "", errGrant
	}
	// The registration's callback must be one this participant may use.
	var uri string
	if g.db.QueryRow("SELECT uri FROM oauth_clients WHERE id=?", id).Scan(&uri) != nil || !slices.Contains(g.cfg.redirects(owner), uri) {
		return "", errGrant
	}
	code := opaque()
	now := time.Now().Unix()
	r, e := g.db.Exec(`UPDATE oauth_clients SET owner=?,connect=?,connect_until=?
 WHERE id=? AND uri=? AND (owner=? OR (owner='' AND pending_until>?))`, owner, digest(code), now+600, id, uri, owner, now)
	if e != nil {
		return "", e
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return "", errGrant
	}
	return code, nil
}

func (g *Gateway) Revoke(owner string) error {
	if !slices.ContainsFunc(g.cfg.Clients, func(c Client) bool { return c.Name == owner }) {
		return errors.New("unknown MCP participant")
	}
	tx, e := g.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.Exec("UPDATE oauth_clients SET connect=NULL WHERE owner=?", owner); e != nil {
		return e
	}
	if _, e = tx.Exec("DELETE FROM grants WHERE owner=?", owner); e != nil {
		return e
	}
	return tx.Commit()
}

// Re-read the local switch on every use. A broken configuration fails closed.
func (g *Gateway) enabled(owner, scope string) bool {
	a := g.clients[owner]
	if a == nil || a.Disabled {
		return false
	}
	cfg, e := Load(g.configPath)
	if e != nil {
		return false
	}
	for _, c := range cfg.Clients {
		if c.Name == owner && !c.Disabled {
			for _, s := range strings.Fields(scope) {
				if !slices.Contains(c.Scopes, s) || !slices.Contains(a.Scopes, s) {
					return false
				}
			}
			return true
		}
	}
	return false
}

type registration struct{ owner, uri, secret string }
type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (g *Gateway) registration(ctx context.Context, db querier, id string) (registration, bool) {
	var c registration
	e := db.QueryRowContext(ctx, "SELECT owner,uri,secret FROM oauth_clients WHERE id=? AND owner<>''", id).Scan(&c.owner, &c.uri, &c.secret)
	mode := "dcr"
	if c.secret != "" {
		mode = "preregistered"
	}
	return c, e == nil && slices.Contains(g.cfg.Registration, mode) && slices.Contains(g.cfg.redirects(c.owner), c.uri)
}

func (g *Gateway) authenticate(ctx context.Context, bearer string) (string, string, []string) {
	var id, owner, family, scope string
	e := g.db.QueryRowContext(ctx, `SELECT client,owner,family,scope FROM grants WHERE access=? AND access_until>? AND resource=?`, digest(bearer), time.Now().Unix(), g.resource()).Scan(&id, &owner, &family, &scope)
	if e == nil {
		if c, ok := g.registration(ctx, g.db, id); ok && c.owner == owner && g.enabled(owner, scope) {
			return owner, id + "." + family, strings.Fields(scope)
		}
	}
	return "", "", nil
}

func (g *Gateway) ActiveParticipant(name string) bool { return g.enabled(name, "") }

// Provision registers a confidential client. An empty redirect is allowed only
// when the participant may use exactly one redirect URI; otherwise it must be
// one of the participant's (or, without its own list, the global) URIs.
func (g *Gateway) Provision(name, redirect string) (string, string, error) {
	if !g.ActiveParticipant(name) {
		return "", "", errGrant
	}
	allowed := g.cfg.redirects(name)
	if redirect == "" {
		if len(allowed) != 1 {
			return "", "", errors.New("the participant may use zero or several allowed_redirect_uris: pass --redirect-uri")
		}
		redirect = allowed[0]
	} else if !slices.Contains(allowed, redirect) {
		return "", "", errors.New("redirect_uri is not in the participant's allowed_redirect_uris")
	}
	return g.registerOwned(redirect, true, name)
}

type ClientInfo struct {
	ClientID     string `json:"client_id"`
	Participant  string `json:"participant"`
	Redirect     string `json:"redirect_uri"`
	Confidential bool   `json:"confidential"`
}

func (g *Gateway) ListClients() ([]ClientInfo, error) {
	rows, err := g.db.Query(`SELECT id,owner,uri,secret != '' FROM oauth_clients
 WHERE owner != '' OR pending_until > ? ORDER BY owner,id`, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ClientInfo{}
	for rows.Next() {
		var c ClientInfo
		if err := rows.Scan(&c.ClientID, &c.Participant, &c.Redirect, &c.Confidential); err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}
