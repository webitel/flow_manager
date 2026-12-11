//go:build integration

package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-gorp/gorp"
	"github.com/lib/pq"

	"github.com/webitel/flow_manager/model"
)

// replicaOnly serves the lookup, which reads the replica, from the test database.
type replicaOnly struct {
	SqlStore
	db *gorp.DbMap
}

func (s replicaOnly) GetReplica() *gorp.DbMap { return s.db }

// Creates its own domain and agents in a transaction that is rolled back. History has
// no FK to cc_queue, so queue IDs are plain numbers.
func TestEmailLastBridgedPostgres(t *testing.T) {
	dsn := os.Getenv("FLOW_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set FLOW_TEST_POSTGRES_DSN to a database with the Webitel schema")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// One connection keeps the store queries inside the transaction.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`begin`); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(`rollback`) //nolint:errcheck // the transaction may already be aborted
	var domainId int64
	var agents pq.Int64Array
	if err := db.QueryRow(`with d as (
    insert into directory.wbt_domain (dc, name, customer_id)
    select coalesce(max(dc), 0) + 1, 'lastbridged-test', gen_random_uuid() from directory.wbt_domain
    returning dc
), a as (
    insert into directory.wbt_auth (id, dc, auth, created_by)
    select n, d.dc, 'lastbridged-' || n, n
    from d, (select (select coalesce(max(id), 0) from directory.wbt_auth) + g as n from generate_series(1, 2) g) ids
    returning id, dc
), u as (
    insert into directory.wbt_user (id, dc, username, password, extension)
    select a.id, a.dc, 'lastbridged-' || a.id, '!', '9' || a.id from a
    returning id, dc
), ag as (
    insert into call_center.cc_agent (id, user_id, domain_id, created_by)
    select (select coalesce(max(id), 0) from call_center.cc_agent) + row_number() over (order by u.id), u.id, u.dc, u.id from u
    returning id
)
select (select dc from d), array(select id from ag order by id)`).Scan(&domainId, &agents); err != nil || len(agents) != 2 {
		t.Fatalf("fixture: %v, %v", agents, err)
	}
	queues := []int64{1, 2}
	wants := make([]model.Variables, len(agents))
	for i, agent := range agents {
		var extension string
		if err := db.QueryRow(`select coalesce(u.extension, '') from call_center.cc_agent a
left join directory.wbt_user u on u.id = a.user_id and u.dc = a.domain_id where a.id = $1`, agent).Scan(&extension); err != nil {
			t.Fatal(err)
		}
		wants[i] = model.Variables{"owner": fmt.Sprint(agent), "ext": extension, "queue": fmt.Sprint(queues[0])}
	}
	s := &SqlEmailStore{replicaOnly{db: &gorp.DbMap{Db: db, Dialect: &PostgresJSONDialect{}}}}
	ctx := context.Background()
	fields := model.Variables{"owner": "agent_id", "ext": "extension", "queue": "queue_id"}
	empty := model.Variables{"owner": "", "ext": "", "queue": ""}
	baseId := -time.Now().UnixNano()
	for i, tc := range []struct {
		name, result, age, local                                                                           string
		unbridged, missingAddress, missingAgent, deletedAgent, otherDomain, otherChannel, otherQueue, tied bool
		latest                                                                                             bool
	}{
		{name: "history", result: "processed", age: "5 minutes", latest: true},
		{name: "space and comma in local part", result: "processed", age: "5 minutes", local: "john doe,jr", latest: true},
		{name: "processing timeout", result: "processing_timeout", age: "5 minutes", latest: true},
		{name: "transfer excluded", result: "transfer", age: "5 minutes"},
		{name: "other result excluded", result: "return", age: "5 minutes"},
		{name: "unbridged excluded", result: "processed", age: "5 minutes", unbridged: true},
		{name: "missing agent excluded", result: "processed", age: "5 minutes", missingAgent: true},
		{name: "deleted agent skipped", result: "processed", age: "5 minutes", deletedAgent: true},
		{name: "missing address excluded", result: "processed", age: "5 minutes", missingAddress: true},
		{name: "domain isolated", result: "processed", age: "5 minutes", otherDomain: true},
		{name: "channel isolated", result: "processed", age: "5 minutes", otherChannel: true},
		{name: "queue filter", result: "processed", age: "5 minutes", otherQueue: true},
		{name: "hours filter", result: "processed", age: "48 hours"},
		{name: "equal timestamps ordered by id", result: "processed", age: "10 minutes", tied: true, latest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			address := fmt.Sprintf("lookup%s-%d-%d@example.com", tc.local, -baseId, i)
			id := baseId + int64(i*2)
			_, err := db.Exec(`insert into call_center.cc_member_attempt_history
    (id, domain_id, channel, queue_id, agent_id, result, joined_at, leaving_at, bridged_at, destination)
values ($1, $2, 'email', $3, $4, 'processed', now() - interval '1 hour', now() - interval '10 minutes', now() - interval '20 minutes', jsonb_build_object('destination', $5::text))`,
				id, domainId, queues[0], agents[0], address)
			if err != nil {
				t.Fatal(err)
			}
			dc, channel, queue, number := domainId, "email", queues[0], address
			if tc.otherDomain {
				dc++
			}
			if tc.otherChannel {
				channel = "chat"
			}
			if tc.otherQueue {
				queue = queues[1]
			}
			if tc.missingAddress {
				number = ""
			}
			var tieId any
			if tc.tied {
				tieId = id
			}
			// An explicit baseline timestamp makes the tie deterministic across transactions.
			query := `insert into call_center.cc_member_attempt_history
    (id, domain_id, channel, queue_id, agent_id, result, joined_at, leaving_at, bridged_at, destination)
select $1, $2, $3, $4, case when $10::boolean then null else $5::integer end, $6,
    now() - interval '3 days', coalesce((select leaving_at from call_center.cc_member_attempt_history where id = $11), now() - $8::interval),
    case when $9::boolean then null else now() - interval '1 hour' end,
    jsonb_build_object('destination', $7::text)`
			agent := agents[1]
			if tc.deletedAgent {
				agent = -1
			}
			args := []any{id + 1, dc, channel, queue, agent, tc.result, number, tc.age, tc.unbridged, tc.missingAgent, tieId}
			if _, err := db.Exec(query, args...); err != nil {
				t.Fatal(err)
			}
			want := wants[0]
			if tc.latest {
				want = wants[1]
			}
			got, appErr := s.LastBridged(ctx, domainId, " "+strings.ToUpper(address)+" ", "24", []int{int(queues[0])}, fields)
			if appErr != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, err %v; want %v", got, appErr, want)
			}
			got, appErr = s.LastBridged(ctx, domainId, address, "24", []int{}, fields)
			if appErr != nil || !reflect.DeepEqual(got, empty) {
				t.Fatalf("empty queue filter: %v, %v", got, appErr)
			}
			if tc.otherQueue {
				got, appErr = s.LastBridged(ctx, domainId, address, "24", nil, fields)
				wantAnyQueue := model.Variables{"owner": wants[1]["owner"], "ext": wants[1]["ext"], "queue": fmt.Sprint(queues[1])}
				if appErr != nil || !reflect.DeepEqual(got, wantAnyQueue) {
					t.Fatalf("no queue filter: %v, %v", got, appErr)
				}
			}
		})
	}
	got, appErr := s.LastBridged(ctx, domainId, fmt.Sprintf("absent-%d@example.com", -baseId), "24", nil, fields)
	if appErr != nil || !reflect.DeepEqual(got, empty) {
		t.Fatalf("no history: %v, %v", got, appErr)
	}
	_, appErr = s.LastBridged(ctx, domainId, "valid@example.com", "invalid", nil, fields)
	if appErr == nil || appErr.Id != "store.sql_email.get_last_bridged.app_error" {
		t.Fatalf("database error hidden: %v", appErr)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, appErr = s.LastBridged(canceled, domainId, "valid@example.com", "24", nil, fields)
	if appErr == nil {
		t.Fatal("cancellation hidden")
	}
}
