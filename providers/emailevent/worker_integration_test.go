//go:build integration

package emailevent

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-gorp/gorp"

	"github.com/webitel/flow_manager/model"
	sqlstore "github.com/webitel/flow_manager/store/pg_store"
)

type masterOnly struct {
	sqlstore.SqlStore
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

// The worker records the launch result of the router in the Inbox.
func TestWorkerRecordsLaunch(t *testing.T) {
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
	if _, err := db.Exec(`create schema flow`); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	if _, err := db.Exec(string(ddl)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := db.Exec(string(upgrade)); err != nil {
		t.Fatalf("add accepted_by: %v", err)
	}
	if _, err := db.Exec(string(route)); err != nil {
		t.Fatalf("add route: %v", err)
	}

	st := sqlstore.NewSqlEmailEventStore(masterOnly{db: &gorp.DbMap{Db: db, Dialect: &sqlstore.PostgresJSONDialect{}}})
	flowId := int64(3)

	tests := []struct {
		name      string
		attempts  int32
		launchErr int // 0: the router starts the Flow
		state     model.EmailEventState
		wantTries int32
	}{
		{name: "a started flow is accepted", state: model.EmailEventStateAccepted},
		{name: "a failed launch is retried", launchErr: http.StatusInternalServerError, state: "pending", wantTries: 1},
		{name: "a schema still missing at the limit fails", attempts: missingSchemaAttempts - 1,
			launchErr: http.StatusNotFound, state: model.EmailEventStateFailed, wantTries: missingSchemaAttempts},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if _, err := db.Exec(`truncate flow.email_event`); err != nil {
				t.Fatalf("truncate: %v", err)
			}

			e := &model.EmailEvent{EventId: "0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60", DomainId: 1, EventType: TypeInboundMessage,
				SchemaVersion: 1, ThreadId: 4, MessageId: 5, FlowId: &flowId, Payload: []byte(validEventWithFlow)}
			if _, appErr := st.Insert(ctx, e); appErr != nil {
				t.Fatalf("insert: %v", appErr)
			}
			if _, err := db.Exec(`update flow.email_event set attempts = $1`, tt.attempts); err != nil {
				t.Fatalf("set attempts: %v", err)
			}

			// A router that answers like EmailRouter.LaunchEmailEvent.
			launcher := launcherFunc(func(context.Context, model.EmailConnection) *model.AppError {
				if tt.launchErr != 0 {
					return model.NewAppError("test", "test", nil, "launch", tt.launchErr)
				}
				return nil
			})
			s := &Server{nodeId: "flow-1", runId: "run", store: st, waker: &fakeWaker{}, log: testLog, launcher: launcher, ctx: ctx}
			w := newWorker(s, 0)

			row, appErr := st.Claim(ctx, w.owner, leaseDuration)
			if appErr != nil || row == nil {
				t.Fatalf("claim: %v, %v", row, appErr)
			}
			w.process(ctx, row)

			var (
				state    model.EmailEventState
				attempts int32
			)
			if err := db.QueryRow(`select state, attempts from flow.email_event`).Scan(&state, &attempts); err != nil {
				t.Fatalf("read row: %v", err)
			}
			if state != tt.state || attempts != tt.wantTries {
				t.Fatalf("state %s, attempts %d; want %s, %d", state, attempts, tt.state, tt.wantTries)
			}
		})
	}
}

const validEventWithFlow = `{"event_id": "0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60", "event_type": "email.message.inbound",
  "schema_version": 1, "domain_id": 1, "profile_id": 2, "flow_id": 3, "thread_id": 4, "message_id": 5,
  "snapshot": {"message_kind": "regular", "thread_kind": "regular"}}`
