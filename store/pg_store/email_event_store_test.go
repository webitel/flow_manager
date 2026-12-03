//go:build integration

package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-gorp/gorp"

	"github.com/webitel/flow_manager/model"
)

// masterOnly is the part of SqlSupplier the store uses; NewSqlSupplier would
// exit the process when the database is unreachable.
type masterOnly struct {
	SqlStore
	db *gorp.DbMap
}

func (s masterOnly) GetMaster() *gorp.DbMap { return s.db }

// tempDatabase creates a database for the test and drops it afterwards; the
// database of dsn stays untouched.
func tempDatabase(t *testing.T, dsn string) *sql.DB {
	t.Helper()

	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	name := fmt.Sprintf("flow_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(`create database ` + name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(`drop database ` + name + ` with (force)`); err != nil {
			t.Errorf("drop database: %v", err)
		}
	})

	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		u.Path = "/" + name
		q := u.Query()
		q.Del("dbname") // lib/pq prefers it to the path
		u.RawQuery = q.Encode()
		dsn = u.String()
	} else {
		dsn += " dbname=" + name // lib/pq takes the last value
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	return db
}

// emailEventStore applies the call_center migrations to a temporary database
// created through FLOW_TEST_POSTGRES_DSN.
func emailEventStore(t *testing.T) (*SqlEmailEventStore, *sql.DB) {
	t.Helper()

	dsn, migration := os.Getenv("FLOW_TEST_POSTGRES_DSN"), os.Getenv("FLOW_EMAIL_EVENT_MIGRATION")
	if dsn == "" || migration == "" {
		t.Skip("set FLOW_TEST_POSTGRES_DSN and FLOW_EMAIL_EVENT_MIGRATION (path to call_center email_service_inbox.sql)")
	}

	ddl, err := os.ReadFile(migration)
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	upgrade, err := os.ReadFile(filepath.Join(filepath.Dir(migration), "email_service_inbox_accepted_by.sql"))
	if err != nil {
		t.Fatalf("read accepted_by migration: %v", err)
	}
	route, err := os.ReadFile(filepath.Join(filepath.Dir(migration), "email_route.sql"))
	if err != nil {
		t.Fatalf("read route migration: %v", err)
	}

	db := tempDatabase(t, dsn)
	for _, query := range []string{`create schema flow`, string(ddl), string(upgrade), string(route)} {
		if _, err := db.Exec(query); err != nil {
			t.Fatalf("prepare database: %v", err)
		}
	}

	dbMap := &gorp.DbMap{Db: db, TypeConverter: typeConverter{}, Dialect: &PostgresJSONDialect{}}

	return &SqlEmailEventStore{masterOnly{db: dbMap}}, db
}

func newEmailEvent(t *testing.T, db *sql.DB) *model.EmailEvent {
	t.Helper()

	var id string
	if err := db.QueryRow(`select gen_random_uuid()::text`).Scan(&id); err != nil {
		t.Fatalf("event id: %v", err)
	}

	return &model.EmailEvent{
		EventId: id, DomainId: 1, EventType: "email.message.inbound", SchemaVersion: 1,
		ThreadId: 10, MessageId: 20, Payload: []byte(`{}`),
	}
}

func TestEmailEventStore(t *testing.T) {
	ctx := context.Background()
	s, db := emailEventStore(t)

	reset := func(t *testing.T) {
		if _, err := db.Exec(`truncate flow.email_event`); err != nil {
			t.Fatalf("truncate: %v", err)
		}
	}

	t.Run("a redelivered event is stored once", func(t *testing.T) {
		reset(t)
		e := newEmailEvent(t, db)

		for i, want := range []bool{true, false} {
			inserted, appErr := s.Insert(ctx, e)
			if appErr != nil || inserted != want {
				t.Fatalf("insert %d: inserted %v, err %v; want %v", i+1, inserted, appErr, want)
			}
		}

		// A failed event returns to pending with no attempts spent; an accepted one stays.
		for _, c := range []struct{ set, state string }{
			{`state = 'failed', attempts = 5, last_error = 'x'`, "pending"},
			{`state = 'accepted', accepted_at = now()`, "accepted"},
		} {
			if _, err := db.Exec(`update flow.email_event set `+c.set+` where event_id = $1`, e.EventId); err != nil {
				t.Fatalf("set state: %v", err)
			}
			inserted, appErr := s.Insert(ctx, e)
			var state string
			var attempts int
			if err := db.QueryRow(`select state, attempts from flow.email_event where event_id = $1`, e.EventId).Scan(&state, &attempts); err != nil {
				t.Fatalf("read row: %v", err)
			}
			if appErr != nil || inserted != (c.state == "pending") || state != c.state || attempts != 0 {
				t.Fatalf("redelivery after %s: inserted %v, err %v, state %s, attempts %d", c.set, inserted, appErr, state, attempts)
			}
		}
	})

	t.Run("a worker that lost its lease cannot finish the row", func(t *testing.T) {
		reset(t)
		e := newEmailEvent(t, db)
		if _, appErr := s.Insert(ctx, e); appErr != nil {
			t.Fatalf("insert: %v", appErr)
		}

		// Two workers of one process: only the worker index tells them apart.
		const oldOwner, newOwner = "flow-1/run/0", "flow-1/run/1"
		claim := func(owner string) {
			t.Helper()
			got, appErr := s.Claim(ctx, owner, time.Minute)
			if appErr != nil || got == nil || got.EventId != e.EventId {
				t.Fatalf("claim by %s: %+v, %v", owner, got, appErr)
			}
		}

		claim(oldOwner)
		if _, err := db.Exec(`update flow.email_event set locked_until = now() - interval '1 second'`); err != nil {
			t.Fatalf("expire lease: %v", err)
		}
		if recovered, appErr := s.RecoverExpired(ctx); appErr != nil || recovered != 1 {
			t.Fatalf("recover: %d, %v", recovered, appErr)
		}
		claim(newOwner)

		if result, appErr := s.MarkAccepted(ctx, oldOwner, e.EventId); appErr != nil || result != model.EmailEventAcceptOwnershipLost {
			t.Fatalf("accept by the old owner: %v, %v", result, appErr)
		}
		if released, appErr := s.Release(ctx, oldOwner, e.EventId, "late", 0); appErr != nil || released {
			t.Fatalf("release by the old owner: %v, %v", released, appErr)
		}

		// The repeat stands for a retry after a commit whose reply was lost.
		for _, want := range []model.EmailEventAcceptResult{model.EmailEventAcceptApplied, model.EmailEventAcceptAlready} {
			if result, appErr := s.MarkAccepted(ctx, newOwner, e.EventId); appErr != nil || result != want {
				t.Fatalf("accept by the new owner: %v, %v; want %v", result, appErr, want)
			}
		}
		if result, appErr := s.MarkAccepted(ctx, oldOwner, e.EventId); appErr != nil || result != model.EmailEventAcceptOwnershipLost {
			t.Fatalf("late accept by the old owner: %v, %v", result, appErr)
		}
	})

	t.Run("cleanup removes only accepted rows past retention", func(t *testing.T) {
		reset(t)

		states := map[string]string{
			"old accepted":   `state = 'accepted', accepted_at = now() - interval '2 hours'`,
			"fresh accepted": `state = 'accepted', accepted_at = now()`,
			"old pending":    `created_at = now() - interval '2 hours'`,
			"old failed":     `state = 'failed', last_error = 'x', created_at = now() - interval '2 hours'`,
		}
		for _, set := range states {
			e := newEmailEvent(t, db)
			if _, appErr := s.Insert(ctx, e); appErr != nil {
				t.Fatalf("insert: %v", appErr)
			}
			if _, err := db.Exec(`update flow.email_event set `+set+` where event_id = $1`, e.EventId); err != nil {
				t.Fatalf("set state: %v", err)
			}
		}

		deleted, appErr := s.DeleteAcceptedBefore(ctx, time.Hour, 10)
		if appErr != nil || deleted != 1 {
			t.Fatalf("cleanup: deleted %d, %v; want 1", deleted, appErr)
		}

		var oldAccepted int
		if err := db.QueryRow(`select count(*) from flow.email_event where accepted_at < now() - interval '1 hour'`).Scan(&oldAccepted); err != nil || oldAccepted != 0 {
			t.Fatalf("old accepted rows left: %d, %v", oldAccepted, err)
		}
	})
}
