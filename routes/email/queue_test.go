package email

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/webitel/wlog"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/webitel/flow_manager/gen/cc"
	"github.com/webitel/flow_manager/model"
)

type fakeEventConn struct {
	model.EmailEventConnection
	vars model.Variables
}

func (c *fakeEventConn) EventId() string   { return "7c9e6679-7425-40de-944b-e07fc1f90ae7" }
func (c *fakeEventConn) ThreadId() int64   { return 42 }
func (c *fakeEventConn) DomainId() int64   { return 1 }
func (c *fakeEventConn) Log() *wlog.Logger { return testLog }
func (c *fakeEventConn) Set(_ context.Context, vars model.Variables) (model.Response, *model.AppError) {
	c.vars = vars
	return model.CallResponseOK, nil
}

type fakeJoiner struct {
	errs  []error
	calls []*cc.EmailJoinToQueueRequest
	res   *cc.EmailJoinToQueueResponse
	set   bool // res is returned as is, even nil
}

func (j *fakeJoiner) EmailJoinToQueue(_ context.Context, in *cc.EmailJoinToQueueRequest) (*cc.EmailJoinToQueueResponse, error) {
	j.calls = append(j.calls, in)
	if len(j.errs) >= len(j.calls) {
		return nil, j.errs[len(j.calls)-1]
	}
	if j.set {
		return j.res, nil
	}
	return &cc.EmailJoinToQueueResponse{AttemptId: 7, QueueId: 3}, nil
}

var testLog = wlog.NewLogger(&wlog.LoggerConfiguration{})

var testRetry = joinRetry{attempts: 3, callTimeout: time.Second, budget: 5 * time.Second, baseDelay: time.Millisecond, maxDelay: time.Millisecond}

func TestJoinEmailQueueRetriesUnavailable(t *testing.T) {
	conn := &fakeEventConn{}
	cli := &fakeJoiner{errs: []error{status.Error(codes.Unavailable, "down"), status.Error(codes.DeadlineExceeded, "slow")}}

	if _, err := joinEmailQueue(context.Background(), cli, conn, 3, testRetry); err != nil {
		t.Fatal(err)
	}
	if len(cli.calls) != 3 {
		t.Fatalf("calls = %d, want 3", len(cli.calls))
	}
	req := cli.calls[0]
	if req.EmailEventId != conn.EventId() || req.ThreadId != 42 || req.DomainId != 1 || req.QueueId != 3 {
		t.Fatalf("request = %+v", req)
	}
	if len(conn.vars) != 2 || conn.vars["cc_attempt_id"] != "7" || conn.vars["cc_queue_id"] != "3" {
		t.Fatalf("vars = %v", conn.vars)
	}
}

func TestJoinEmailQueueDoesNotRetryPermanentError(t *testing.T) {
	cli := &fakeJoiner{errs: []error{status.Error(codes.FailedPrecondition, `{"id":"store.sql_member.email_join.queue_disabled"}`)}}

	_, err := joinEmailQueue(context.Background(), cli, &fakeEventConn{}, 3, testRetry)
	if err == nil || err.Id != "email.join_queue.queue_disabled" || len(cli.calls) != 1 {
		t.Fatalf("err = %v, calls = %d", err, len(cli.calls))
	}
}

func TestJoinQueueRejectsLegacyConnection(t *testing.T) {
	var legacy model.EmailConnection
	_, err := (&Router{}).joinQueue(context.Background(), nil, legacy, nil)
	if err == nil || err.Id != "email.join_queue.not_supported" {
		t.Fatalf("err = %v", err)
	}
}

func TestJoinEmailQueueRejectsInvalidResponse(t *testing.T) {
	cases := map[string]*cc.EmailJoinToQueueResponse{
		"nil":        nil,
		"no attempt": {QueueId: 3},
		"no queue":   {AttemptId: 7},
	}
	for name, res := range cases {
		conn := &fakeEventConn{}
		_, err := joinEmailQueue(context.Background(), &fakeJoiner{res: res, set: true}, conn, 3, testRetry)
		if err == nil || err.Id != "email.join_queue.invalid_response" || conn.vars != nil {
			t.Errorf("%s: err = %v, vars = %v", name, err, conn.vars)
		}
	}
}

// mergingConn keeps every variable set, as a real connection does.
type mergingConn struct {
	fakeEventConn
}

func (c *mergingConn) Set(_ context.Context, vars model.Variables) (model.Response, *model.AppError) {
	if c.vars == nil {
		c.vars = model.Variables{}
	}
	maps.Copy(c.vars, vars)
	return model.CallResponseOK, nil
}

// Once the retries run out the schema sees the ID of the failure; a later join clears it.
func TestJoinErrorVariable(t *testing.T) {
	ctx := context.Background()
	conn := &mergingConn{}
	down := status.Error(codes.Unavailable, "down")

	_, appErr := joinEmailQueue(ctx, &fakeJoiner{errs: []error{down, down, down}}, conn, 3, testRetry)
	setJoinError(ctx, conn, appErr)
	if conn.vars["cc_join_error"] != "email.join_queue.unavailable" {
		t.Fatalf("after failure: vars = %v", conn.vars)
	}

	_, appErr = joinEmailQueue(ctx, &fakeJoiner{}, conn, 3, testRetry)
	setJoinError(ctx, conn, appErr)
	if conn.vars["cc_join_error"] != "" || conn.vars["cc_attempt_id"] != "7" {
		t.Fatalf("after join: vars = %v", conn.vars)
	}
}
