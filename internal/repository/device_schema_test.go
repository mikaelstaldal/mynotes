package repository

import (
	"context"
	"github.com/mikaelstaldal/go-server-common/devicegrant"
	"github.com/mikaelstaldal/go-server-common/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestDeviceSchemaMatchesSharedDDL(t *testing.T) { assert.Equal(t, devicegrant.DDL, deviceSchemaV8) }

func TestTokenMigrationPreservesNotes(t *testing.T) {
	db, err := sqlite.Open(t.TempDir()+"/old.sqlite", 5000, migrations[:7])
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(`INSERT INTO notes(slug,title,content,created_at,updated_at) VALUES('old','Old note','keep me','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	require.NoError(t, err)
	require.NoError(t, InitSchema(db))
	require.NoError(t, InitSchema(db))
	var content string
	require.NoError(t, db.QueryRowContext(context.Background(), `SELECT content FROM notes WHERE slug='old'`).Scan(&content))
	assert.Equal(t, "keep me", content)
	for _, table := range []string{"api_tokens", "device_authorizations"} {
		var count int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM `+table).Scan(&count))
		assert.Zero(t, count)
	}
}

func TestAdmissionSchemaMatchesSharedDDL(t *testing.T) {
	assert.Equal(t, devicegrant.AdmissionDDL, deviceAdmissionSchemaV10)
}

func TestAdmissionUpgradePreservesRows(t *testing.T) {
	db, err := sqlite.Open(t.TempDir()+"/old.sqlite", 5000, migrations[:9])
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(`INSERT INTO api_tokens(name,slug,token_hash,created_at,expires_at) VALUES('keep','keep',X'01','2026-01-01T00:00:00Z','2099-01-01T00:00:00Z')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO device_authorizations(device_code_hash,user_code,client_id,name,requested_scope,requested_lifetime,requester,created_at,expires_at,interval) VALUES(X'02','ABCD-EFGH','mynotes-token','keep','[]','1h','192.0.2.1','2026-01-01T00:00:00Z','2099-01-01T00:00:00Z',5)`)
	require.NoError(t, err)
	require.NoError(t, InitSchema(db))
	for _, table := range []string{"api_tokens", "device_authorizations"} {
		var count int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM `+table).Scan(&count))
		assert.Equal(t, 1, count)
	}
	_, err = db.Exec(`INSERT INTO device_authorization_rates VALUES('test','2026-01-01T00:00:00Z',1)`)
	require.NoError(t, err)
}
