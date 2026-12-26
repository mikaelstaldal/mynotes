package token

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mikaelstaldal/go-server-common/devicegrant"
	"github.com/mikaelstaldal/mynotes/internal/repository"
	"github.com/stretchr/testify/require"
)

func TestConfiguredAdmissionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		count  int
		status string
	}{
		{"pending", 10, "pending"}, {"retained", 100, "approved"}, {"global issuance", 30, "clear"}, {"requester issuance", 6, "same"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := testStore(t)
			g := store.DeviceGrant("https://example.org/device-approval.html")
			now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
			g.Now = func() time.Time { return now }
			for i := 0; i <= tc.count; i++ {
				ip := fmt.Sprintf("192.0.2.%d:1234", i+1)
				if tc.status == "same" {
					ip = "192.0.2.1:1234"
				}
				r := httptest.NewRequest("POST", "/", strings.NewReader("client_id=mynotes-token&name=Reader"))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.RemoteAddr = ip
				w := httptest.NewRecorder()
				g.Authorize(w, r)
				if i == tc.count {
					require.Equal(t, 429, w.Code, w.Body.String())
					require.Contains(t, w.Body.String(), "temporarily_unavailable")
					break
				}
				require.Equal(t, 200, w.Code, w.Body.String())
				if tc.status == "approved" {
					_, err := store.DB.Exec(`UPDATE device_authorizations SET status='approved', expires_at='2099-01-01T00:00:00Z'`)
					require.NoError(t, err)
					now = now.Add(time.Minute)
				}
				if tc.status == "clear" || tc.status == "same" {
					w = httptest.NewRecorder()
					g.ClearPending(w, httptest.NewRequest("POST", "/", nil))
					require.Equal(t, 200, w.Code)
				}
			}
		})
	}
}

func TestRequesterNormalizationAndRecovery(t *testing.T) {
	for _, ips := range [][]string{{"192.0.2.1:1", "[::ffff:192.0.2.1]:1"}, {"[2001:db8:1:2::1]:1", "[2001:db8:1:2::2]:1"}} {
		t.Run(ips[0], func(t *testing.T) {
			store := testStore(t)
			g := store.DeviceGrant("https://example.org/device-approval.html")
			for i := 0; i < 4; i++ {
				r := httptest.NewRequest("POST", "/", strings.NewReader("client_id=mynotes-token&name=Reader"))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.RemoteAddr = ips[i%2]
				w := httptest.NewRecorder()
				g.Authorize(w, r)
				if i == 3 {
					require.Equal(t, 429, w.Code)
				} else {
					require.Equal(t, 200, w.Code)
				}
			}
		})
	}
	store := testStore(t)
	g := store.DeviceGrant("https://example.org/device-approval.html")
	now := time.Now().UTC()
	g.Now = func() time.Time { return now }
	r := httptest.NewRequest("POST", "/", strings.NewReader("client_id=mynotes-token&name=Reader"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr = "192.0.2.1:1"
	w := httptest.NewRecorder()
	g.Authorize(w, r)
	require.Equal(t, 200, w.Code)
	var a devicegrant.Authorization
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &a))
	w = httptest.NewRecorder()
	g.Pending(w, httptest.NewRequest("GET", "/", nil))
	require.Contains(t, w.Body.String(), "Reader")
	w = httptest.NewRecorder()
	g.ClearPending(w, httptest.NewRequest("POST", "/", nil))
	require.JSONEq(t, `{"cleared":1}`, w.Body.String())
	r = httptest.NewRequest("POST", "/", strings.NewReader("client_id=mynotes-token&grant_type=urn:ietf:params:oauth:grant-type:device_code&device_code="+a.DeviceCode))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	g.Poll(w, r)
	require.Contains(t, w.Body.String(), "invalid_grant")
}

func TestAdmissionCountersSurviveReopen(t *testing.T) {
	path := t.TempDir() + "/persistent.sqlite"
	db, err := repository.OpenDB(path, 5000)
	require.NoError(t, err)
	now := time.Now().UTC()
	for cycle := 0; cycle < 2; cycle++ {
		g := (Store{DB: db}).DeviceGrant("https://example.org/device-approval.html")
		g.Now = func() time.Time { return now }
		for i := 0; i < 3; i++ {
			r := httptest.NewRequest("POST", "/", strings.NewReader("client_id=mynotes-token&name=Reader"))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.RemoteAddr = "192.0.2.1:1"
			w := httptest.NewRecorder()
			g.Authorize(w, r)
			require.Equal(t, 200, w.Code, w.Body.String())
			w = httptest.NewRecorder()
			g.ClearPending(w, httptest.NewRequest("POST", "/", nil))
		}
		require.NoError(t, db.Close())
		db, err = repository.OpenDB(path, 5000)
		require.NoError(t, err)
	}
	defer db.Close()
	g := (Store{DB: db}).DeviceGrant("https://example.org/device-approval.html")
	g.Now = func() time.Time { return now }
	r := httptest.NewRequest("POST", "/", strings.NewReader("client_id=mynotes-token&name=Reader"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr = "192.0.2.1:1"
	w := httptest.NewRecorder()
	g.Authorize(w, r)
	require.Equal(t, 429, w.Code, w.Body.String())
}

// Approval and denial free pending capacity immediately, while the decided
// rows stay exchangeable (approved) or report access_denied (denied).
func TestDecisionsReleasePendingSlots(t *testing.T) {
	store := testStore(t)
	g := store.DeviceGrant("https://example.org/device-approval.html")
	now := time.Now().UTC().Truncate(time.Second)
	g.Now = func() time.Time { return now }
	authorize := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/", strings.NewReader("client_id=mynotes-token&name=Reader"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr = "192.0.2.1:1"
		w := httptest.NewRecorder()
		g.Authorize(w, r)
		return w
	}
	start := func() devicegrant.Authorization {
		w := authorize()
		require.Equal(t, 200, w.Code, w.Body.String())
		var a devicegrant.Authorization
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &a))
		return a
	}
	decide := func(a devicegrant.Authorization, body string) {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.SetPathValue("user_code", a.UserCode)
		w := httptest.NewRecorder()
		g.Approval(w, r)
		require.Equal(t, 200, w.Code, w.Body.String())
	}
	poll := func(a devicegrant.Authorization) string {
		r := httptest.NewRequest("POST", "/", strings.NewReader("client_id=mynotes-token&grant_type=urn:ietf:params:oauth:grant-type:device_code&device_code="+a.DeviceCode))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		g.Poll(w, r)
		return w.Body.String()
	}
	first, second := start(), start()
	start()
	require.Equal(t, 429, authorize().Code)
	decide(first, `{"approve":true,"scope":[],"lifetime":"1h"}`)
	start()
	require.Equal(t, 429, authorize().Code)
	decide(second, `{"approve":false}`)
	start()
	require.Equal(t, 429, authorize().Code)
	now = now.Add(10 * time.Second)
	require.Contains(t, poll(first), "access_token")
	require.Contains(t, poll(second), "access_denied")
}
