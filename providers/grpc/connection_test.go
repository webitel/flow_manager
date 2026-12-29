package grpc

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/gen/workflow"
	"github.com/webitel/flow_manager/model"
)

func TestConnection_ResultWithoutReader(t *testing.T) {
	if wlog.GlobalLogger() == nil {
		wlog.InitGlobalLogger(wlog.NewLogger(&wlog.LoggerConfiguration{EnableConsole: false}))
	}

	tests := []struct {
		name     string
		call     func(ctx context.Context, s *server) error
		canceled bool // the caller is gone before the schema sends the result
	}{
		{name: "StartFlow", call: func(ctx context.Context, s *server) error {
			_, err := s.StartFlow(ctx, &workflow.StartFlowRequest{})

			return err
		}},
		{name: "StartSyncFlow", call: func(ctx context.Context, s *server) error {
			_, err := s.StartSyncFlow(ctx, &workflow.StartSyncFlowRequest{})

			return err
		}},
		{name: "DistributeAttempt, canceled", canceled: true, call: func(ctx context.Context, s *server) error {
			_, err := s.DistributeAttempt(ctx, &workflow.DistributeAttemptRequest{})

			return err
		}},
		{name: "ResultAttempt, canceled", canceled: true, call: func(ctx context.Context, s *server) error {
			_, err := s.ResultAttempt(ctx, &workflow.ResultAttemptRequest{})

			return err
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				s := &server{consume: make(chan model.Connection)}
				called := make(chan error, 1)

				go func() { called <- tt.call(ctx, s) }()

				conn := (<-s.consume).(*Connection)

				if tt.canceled {
					cancel()

					if err := <-called; err == nil {
						t.Fatal("canceled call returned no error")
					}
				}

				sent := false

				go func() {
					conn.Result(&workflow.DistributeAttemptResponse{})

					sent = true
				}()

				synctest.Wait()

				if !sent {
					t.Error("Result() is blocked, nobody reads it")
					<-conn.result // let the goroutine finish
				}
			})
		})
	}
}
