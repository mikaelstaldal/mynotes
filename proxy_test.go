package main

import (
	"github.com/mikaelstaldal/go-server-common/hostguard"
	"github.com/mikaelstaldal/mynotes/internal/repository"
	"github.com/mikaelstaldal/mynotes/internal/token"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTrustedProxyConfiguration(t *testing.T) {
	for _, cidr := range []string{"bogus", "", "192.0.2.1", "0.0.0.0/0", "::/0", "192.0.2.3/0", "::ffff:0.0.0.0/96"} {
		_, err := trustedProxyPolicy([]string{cidr})
		require.Error(t, err)
	}
}

func TestProxyWholeMiddlewareStack(t *testing.T) {
	old := configuredClientIP
	t.Cleanup(func() { configuredClientIP = old })
	var err error
	configuredClientIP, err = trustedProxyPolicy([]string{"127.0.0.0/8"})
	require.NoError(t, err)
	policy, err := hostguard.New("", "127.0.0.1", 8080)
	require.NoError(t, err)
	h, err := serverMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.RemoteAddr)) }), policy, "", "", "", "default-src 'self'")
	require.NoError(t, err)
	for _, tc := range []struct {
		peer, header, want string
		status             int
	}{
		{"127.0.0.1:1234", "192.0.2.1", "192.0.2.1:1234", 200},
		{"192.0.2.2:1234", "192.0.2.1", "192.0.2.2:1234", 200},
		{"127.0.0.1:1234", "192.0.2.1, 127.0.0.2", "192.0.2.1:1234", 200},
		{"127.0.0.1:1234", "malformed", "", 400},
	} {
		r := httptest.NewRequest("GET", "http://127.0.0.1:8080/non-device", nil)
		r.RemoteAddr = tc.peer
		r.Header.Set("X-Forwarded-For", tc.header)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Equal(t, tc.status, w.Code)
		if tc.status == 200 {
			require.Equal(t, tc.want, w.Body.String())
		}
	}
}

func TestProxyDeviceAdmission(t *testing.T) {
	old := configuredClientIP
	t.Cleanup(func() { configuredClientIP = old })
	var err error
	configuredClientIP, err = trustedProxyPolicy([]string{"127.0.0.0/8"})
	require.NoError(t, err)
	db, err := repository.OpenDB(t.TempDir()+"/test.sqlite", 5000)
	require.NoError(t, err)
	defer db.Close()
	store := token.Store{DB: db}
	mux := http.NewServeMux()
	token.MountDeviceGrant(mux, store.DeviceGrant("http://localhost:8080/device-approval.html"))
	policy, err := hostguard.New("", "127.0.0.1", 8080)
	require.NoError(t, err)
	h, err := serverMiddleware(mux, policy, "", "", "", "", &store)
	require.NoError(t, err)
	for _, tc := range []struct {
		ip     string
		status int
	}{{"192.0.2.1", 200}, {"192.0.2.1", 200}, {"192.0.2.1", 200}, {"192.0.2.1", 429}, {"192.0.2.2", 200}} {
		r := httptest.NewRequest("POST", "http://localhost:8080/api/v1/oauth/device_authorization", strings.NewReader("client_id=mynotes-token&name=Reader"))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("X-Forwarded-For", tc.ip)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Equal(t, tc.status, w.Code, w.Body.String())
	}
}
