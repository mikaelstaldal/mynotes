package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mikaelstaldal/go-server-common/devicegrant"
	"github.com/mikaelstaldal/go-server-common/hostguard"
	"github.com/mikaelstaldal/mynotes/internal/repository"
	"github.com/mikaelstaldal/mynotes/internal/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeviceLoginFullStack(t *testing.T) {
	db, err := repository.OpenDB(t.TempDir()+"/app.sqlite", 5000)
	require.NoError(t, err)
	defer db.Close()
	store := &token.Store{DB: db}
	now := time.Now().UTC().Truncate(time.Second)
	grant := store.DeviceGrant(token.DeviceVerificationURI("http://localhost:8080", "127.0.0.1", 8080))
	grant.Now = func() time.Time { return now }
	mux := http.NewServeMux()
	token.MountDeviceGrant(mux, grant)
	mux.HandleFunc("GET /api/v1/notes", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"items":[]}`)) })
	authFile := filepath.Join(t.TempDir(), "htpasswd")
	require.NoError(t, os.WriteFile(authFile, []byte("alice:$2y$05$YjuAjU9iJvJ8KhdNm5UFSurCx2d/Y4BqmPeg/3t1ybsqlysbbwtQ6\n"), 0600))
	policy, err := hostguard.New("http://localhost:8080", "127.0.0.1", 8080)
	require.NoError(t, err)
	h, err := serverMiddleware(mux, policy, "http://localhost:8080", authFile, "MyNotes", "default-src 'self'", store)
	require.NoError(t, err)
	send := func(method, path, body, content, credentials, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://localhost:8080"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", content)
		r.Header.Set("User-Agent", "mynotes-token test")
		if credentials == "basic" {
			r.SetBasicAuth("alice", "s3cret")
		} else if credentials != "" {
			r.Header.Set("Authorization", "Bearer "+credentials)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	start := func() devicegrant.Authorization {
		w := send("POST", "/api/v1/oauth/device_authorization", url.Values{"client_id": {"mynotes-token"}, "name": {"Reader"}, "lifetime": {"7d"}}.Encode(), "application/x-www-form-urlencoded", "", "")
		require.Equal(t, 200, w.Code, w.Body.String())
		var a devicegrant.Authorization
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &a))
		return a
	}
	poll := func(a devicegrant.Authorization) *httptest.ResponseRecorder {
		return send("POST", "/api/v1/oauth/token", url.Values{"client_id": {"mynotes-token"}, "grant_type": {devicegrant.GrantType}, "device_code": {a.DeviceCode}}.Encode(), "application/x-www-form-urlencoded", "", "")
	}
	assert.Equal(t, 401, send("POST", "/api/v1/oauth%2Ftoken", "grant_type=x", "application/x-www-form-urlencoded", "", "").Code)
	for _, scope := range []string{"note:1", "tag:private", "*", "read"} {
		w := send("POST", "/api/v1/oauth/device_authorization", url.Values{"client_id": {"mynotes-token"}, "name": {"Reader"}, "scope": {scope}}.Encode(), "application/x-www-form-urlencoded", "", "")
		assert.Equal(t, 400, w.Code)
		assert.Contains(t, w.Body.String(), "invalid_scope")
	}
	a := start()
	approval := "/api/v1/oauth/device/" + a.UserCode
	assert.Equal(t, 401, send("GET", approval, "", "", "", "").Code)
	assert.Equal(t, 401, send("POST", approval, `{"approve":false}`, "application/json", "", "").Code)
	w := send("GET", approval, "", "", "basic", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	var pending devicegrant.Request
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &pending))
	assert.Empty(t, pending.Scope)
	assert.Equal(t, "7d", pending.Lifetime)
	assert.Contains(t, pending.Requester, "mynotes-token test")
	assert.Contains(t, poll(a).Body.String(), "authorization_pending")
	assert.Contains(t, poll(a).Body.String(), "slow_down")
	assert.Equal(t, 403, send("POST", approval, `{"approve":false}`, "application/json", "basic", "http://evil.test").Code)
	assert.Equal(t, 400, send("POST", approval, `{"approve":true,"scope":["note:1"],"lifetime":"1d"}`, "application/json", "basic", "").Code)
	w = send("POST", approval, `{"approve":true,"scope":[],"lifetime":"1d"}`, "application/json", "basic", "http://localhost:8080")
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.Equal(t, 404, send("POST", approval, `{"approve":false}`, "application/json", "basic", "").Code)
	now = now.Add(10 * time.Second)
	w = poll(a)
	require.Equal(t, 200, w.Code, w.Body.String())
	var issued devicegrant.Token
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &issued))
	assert.NotEmpty(t, issued.Slug)
	assert.Empty(t, issued.Scope)
	assert.Equal(t, "Bearer", issued.TokenType)
	assert.Contains(t, poll(a).Body.String(), "invalid_grant")
	valid, err := store.Validate(issued.AccessToken)
	require.NoError(t, err)
	assert.True(t, valid)
	assert.Equal(t, 200, send("GET", "/api/v1/notes", "", "", issued.AccessToken, "").Code)
	for _, route := range []struct{ method, path string }{{"POST", "/api/v1/oauth/device_authorization"}, {"POST", "/api/v1/oauth/token"}, {"GET", approval}, {"HEAD", approval}, {"POST", approval}} {
		assert.Equal(t, 403, send(route.method, route.path, `{}`, "application/json", issued.AccessToken, "").Code)
	}
	denied := start()
	assert.Equal(t, 200, send("POST", "/api/v1/oauth/device/"+denied.UserCode, `{"approve":false}`, "application/json", "basic", "").Code)
	assert.Contains(t, poll(denied).Body.String(), "access_denied")
	assert.Contains(t, poll(denied).Body.String(), "invalid_grant")
	expired := start()
	now = now.Add(600 * time.Second)
	assert.Contains(t, poll(expired).Body.String(), "expired_token")
	assert.Equal(t, 404, send("GET", "/api/v1/oauth/device/"+expired.UserCode, "", "", "basic", "").Code)
	// Public protocol still has Host, CSRF, body limits and no bearer bypass.
	assert.Equal(t, 403, send("POST", "/api/v1/oauth/device_authorization", "client_id=mynotes-token&name=x", "application/x-www-form-urlencoded", "", "http://evil.test").Code)
	r := httptest.NewRequest("POST", "http://foreign.test/api/v1/oauth/device_authorization", strings.NewReader("client_id=mynotes-token&name=x"))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	assert.Equal(t, 421, w.Code)
	assert.Equal(t, 400, send("POST", "/api/v1/oauth/device_authorization", "client_id=mynotes-token&name="+strings.Repeat("x", 8192), "application/x-www-form-urlencoded", "", "").Code)
}

// TestDeviceRecoveryFullStack exercises the pending list and clear-pending
// routes through the real middleware stack with Basic authentication
// configured: refused anonymous, bearer, cross-origin and foreign-Host access;
// expired rows neither listed nor counted; approved exchanges and ordinary
// denial outcomes preserved; capacity reclaimed; and a repeated clear.
func TestDeviceRecoveryFullStack(t *testing.T) {
	db, err := repository.OpenDB(t.TempDir()+"/app.sqlite", 5000)
	require.NoError(t, err)
	defer db.Close()
	store := &token.Store{DB: db}
	t0 := time.Now().UTC().Truncate(time.Second)
	now := t0
	grant := store.DeviceGrant(token.DeviceVerificationURI("http://localhost:8080", "127.0.0.1", 8080))
	grant.Now = func() time.Time { return now }
	mux := http.NewServeMux()
	token.MountDeviceGrant(mux, grant)
	authFile := filepath.Join(t.TempDir(), "htpasswd")
	require.NoError(t, os.WriteFile(authFile, []byte("alice:$2y$05$YjuAjU9iJvJ8KhdNm5UFSurCx2d/Y4BqmPeg/3t1ybsqlysbbwtQ6\n"), 0600))
	policy, err := hostguard.New("http://localhost:8080", "127.0.0.1", 8080)
	require.NoError(t, err)
	h, err := serverMiddleware(mux, policy, "http://localhost:8080", authFile, "MyNotes", "default-src 'self'", store)
	require.NoError(t, err)
	_, bearer, err := store.Create("existing", time.Now().Add(time.Hour))
	require.NoError(t, err)
	send := func(method, host, path, body, credentials, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
		if strings.HasPrefix(body, "{") {
			r.Header.Set("Content-Type", "application/json")
		} else if body != "" {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		r.Header.Set("User-Agent", "mynotes-token test")
		if credentials == "basic" {
			r.SetBasicAuth("alice", "s3cret")
		} else if credentials != "" {
			r.Header.Set("Authorization", "Bearer "+credentials)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const host = "localhost:8080"
	const pendingPath = "/api/v1/oauth/device/pending"
	const clearPath = "/api/v1/oauth/device/clear-pending"
	authorize := func(name string) *httptest.ResponseRecorder {
		return send("POST", host, "/api/v1/oauth/device_authorization", url.Values{"client_id": {"mynotes-token"}, "name": {name}}.Encode(), "", "")
	}
	start := func(name string) devicegrant.Authorization {
		w := authorize(name)
		require.Equal(t, 200, w.Code, w.Body.String())
		var a devicegrant.Authorization
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &a))
		return a
	}
	decide := func(a devicegrant.Authorization, body string) {
		w := send("POST", host, "/api/v1/oauth/device/"+a.UserCode, body, "basic", "")
		require.Equal(t, 200, w.Code, w.Body.String())
	}
	poll := func(a devicegrant.Authorization) *httptest.ResponseRecorder {
		return send("POST", host, "/api/v1/oauth/token", url.Values{"client_id": {"mynotes-token"}, "grant_type": {devicegrant.GrantType}, "device_code": {a.DeviceCode}}.Encode(), "", "")
	}
	listNames := func() []string {
		w := send("GET", host, pendingPath, "", "basic", "")
		require.Equal(t, 200, w.Code, w.Body.String())
		var requests []devicegrant.Request
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &requests))
		names := []string{}
		for _, req := range requests {
			names = append(names, req.Name)
		}
		return names
	}
	clear := func() string {
		w := send("POST", host, clearPath, "", "basic", "http://localhost:8080")
		require.Equal(t, 200, w.Code, w.Body.String())
		return w.Body.String()
	}
	rows := func() int {
		var count int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM device_authorizations`).Scan(&count))
		return count
	}

	// Rows that are expired by the time of the clear: one pending, one denied.
	expiredPending := start("Expired pending")
	decide(start("Expired denied"), `{"approve":false}`)
	now = t0.Add(5 * time.Minute)
	approved := start("Approved")
	decide(approved, `{"approve":true,"scope":[],"lifetime":"1d"}`)
	deniedPolled := start("Denied polled")
	decide(deniedPolled, `{"approve":false}`)
	deniedRetained := start("Denied retained")
	decide(deniedRetained, `{"approve":false}`)
	// An ordinary denial retains its row until the client polls access_denied.
	assert.Contains(t, poll(deniedPolled).Body.String(), "access_denied")
	live := []devicegrant.Authorization{start("Live 1"), start("Live 2")}
	// Expired pending + two live: the per-requester pending cap is full.
	w := authorize("Over cap")
	assert.Equal(t, 429, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "temporarily_unavailable")
	// Expire the first two rows without another authorization, which would
	// purge them, so they are still stored when clear runs.
	now = t0.Add(11 * time.Minute)
	before := rows()
	require.Equal(t, 6, before)

	// Access control on both routes, through the full stack.
	for _, route := range []struct{ method, path string }{{"GET", pendingPath}, {"HEAD", pendingPath}, {"POST", clearPath}} {
		assert.Equal(t, 401, send(route.method, host, route.path, "", "", "").Code, route)
		assert.Equal(t, 403, send(route.method, host, route.path, "", bearer, "").Code, route)
		assert.Equal(t, 401, send(route.method, host, route.path, "", "bogus", "").Code, route)
		assert.Equal(t, 421, send(route.method, "foreign.test", route.path, "", "basic", "").Code, route)
	}
	// Noncanonical encodings are not a way around authentication.
	assert.Equal(t, 401, send("POST", host, "/api/v1/oauth/device%2Fclear-pending", "", "", "").Code)
	assert.Equal(t, 401, send("GET", host, "/api/v1/oauth/device%2Fpending", "", "", "").Code)
	// Clearing is a state change: cross-origin and null-origin posts are refused.
	assert.Equal(t, 403, send("POST", host, clearPath, "", "basic", "http://evil.test").Code)
	assert.Equal(t, 403, send("POST", host, clearPath, "", "basic", "null").Code)
	r := httptest.NewRequest("POST", "http://"+host+clearPath, nil)
	r.SetBasicAuth("alice", "s3cret")
	r.Header.Set("Referer", "http://evil.test/page")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	assert.Equal(t, 403, w.Code)
	// GET on the clear route is not a clear (it falls to the code lookup).
	assert.Equal(t, 404, send("GET", host, clearPath, "", "basic", "").Code)
	assert.Equal(t, before, rows(), "refused requests must not clear anything")

	// Only live pending rows are listed; expired and decided rows are not.
	assert.ElementsMatch(t, []string{"Live 1", "Live 2"}, listNames())

	// Clear counts the two live pending rows and the retained denial, not the
	// expired rows, the approved grant or the already-polled denial.
	assert.JSONEq(t, `{"cleared":3}`, clear())
	assert.JSONEq(t, `{"cleared":0}`, clear(), "a repeated clear deletes nothing")
	assert.Equal(t, 3, rows(), "approved and expired rows are not cleared")
	assert.Equal(t, []string{}, listNames())

	// Cleared clients restart; this deliberately differs from access_denied.
	for _, a := range append(live, deniedRetained) {
		assert.Contains(t, poll(a).Body.String(), "invalid_grant")
	}
	// The expired row was left alone, so its client still learns it expired.
	assert.Contains(t, poll(expiredPending).Body.String(), "expired_token")

	// The approved exchange survives the clear and mints a working token.
	w = poll(approved)
	require.Equal(t, 200, w.Code, w.Body.String())
	var issued devicegrant.Token
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &issued))
	valid, err := store.Validate(issued.AccessToken)
	require.NoError(t, err)
	assert.True(t, valid)
	assert.Contains(t, poll(approved).Body.String(), "invalid_grant", "exchange stays single-use")
	valid, err = store.Validate(bearer)
	require.NoError(t, err)
	assert.True(t, valid, "existing tokens are preserved")

	// Pending capacity is reclaimed: two live rows held two of three slots,
	// so without the clear the second start below would be refused.
	start("After clear 1")
	start("After clear 2")
	start("After clear 3")
	assert.Equal(t, 429, authorize("Over cap again").Code)
	assert.ElementsMatch(t, []string{"After clear 1", "After clear 2", "After clear 3"}, listNames())
}
