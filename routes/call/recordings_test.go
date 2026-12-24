package call

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/webitel/flow_manager/flow"
	"github.com/webitel/flow_manager/model"
)

type recordCall struct {
	model.Call

	vars map[string]string
	name string
}

func (c *recordCall) IVRQueueId() *int { return nil }

func (c *recordCall) Get(name string) (string, bool) {
	v, ok := c.vars[name]

	return v, ok
}

func (c *recordCall) RecordSession(_ context.Context, args *model.RecordSessionArgs) (model.Response, *model.AppError) {
	c.name = args.Name

	return model.CallResponseOK, nil
}

func (c *recordCall) RecordFile(_ context.Context, name, _ string, _, _, _ int) (model.Response, *model.AppError) {
	c.name = name

	return model.CallResponseOK, nil
}

func TestRecordNames(t *testing.T) {
	r := &Router{}

	tests := []struct {
		name   string
		record func(ctx context.Context, call model.Call) *model.AppError
		want   string
	}{
		{
			name: "session default",
			record: func(ctx context.Context, call model.Call) *model.AppError {
				_, err := r.recordSession(ctx, &flow.Flow{}, call, map[string]any{})

				return err
			},
			want: "946684800_%2B380441234567_100",
		},
		{
			name:   "all calls",
			record: r.startRecordAllCalls,
			want:   "946684800_%2B380441234567_100_auto",
		},
		{
			name: "file default",
			record: func(ctx context.Context, call model.Call) *model.AppError {
				_, err := r.recordFile(ctx, &flow.Flow{}, call, map[string]any{})

				return err
			},
			want: "recordFile_946684800",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// synctest starts the clock at 2000-01-01 00:00:00 UTC.
			synctest.Test(t, func(t *testing.T) {
				call := &recordCall{vars: map[string]string{
					"caller_id_number":   "+380441234567",
					"destination_number": "100",
				}}

				if err := tc.record(t.Context(), call); err != nil {
					t.Fatal(err)
				}

				if call.name != tc.want {
					t.Fatalf("name = %q, want %q", call.name, tc.want)
				}
			})
		})
	}
}

func TestRecordSessionArgToRequest(t *testing.T) {
	tests := []struct {
		name           string
		in             RecordSessionArg
		vars           map[string]string
		wantType       string
		wantForce      bool
		wantStartedVar string
	}{
		{
			name:           "extra format forced first time",
			in:             RecordSessionArg{Type: "mp4"},
			wantType:       "mp4",
			wantForce:      true,
			wantStartedVar: "wbt_record_session_path_started",
		},
		{
			name:           "extra format already started on path var",
			in:             RecordSessionArg{Type: "mp4"},
			vars:           map[string]string{"wbt_record_session_path_started": "true"},
			wantType:       "mp4",
			wantForce:      false,
			wantStartedVar: "wbt_record_session_path_started",
		},
		{
			name:           "type normalized",
			in:             RecordSessionArg{Type: " MP4 "},
			wantType:       "mp4",
			wantForce:      true,
			wantStartedVar: "wbt_record_session_path_started",
		},
		{
			name:           "extra format on own path var",
			in:             RecordSessionArg{Type: "wav", SetVar: "video_path"},
			vars:           map[string]string{"wbt_record_session_path_started": "true"},
			wantType:       "wav",
			wantForce:      true,
			wantStartedVar: "video_path_started",
		},
		{
			name:     "default format keeps dedupe",
			in:       RecordSessionArg{Type: "MP3"},
			wantType: "mp3",
		},
		{
			name:     "empty format defaults to mp3",
			in:       RecordSessionArg{Type: " "},
			wantType: defaultRecordSessionFormat,
		},
		{
			name:      "explicit force kept for default format",
			in:        RecordSessionArg{Type: "mp3", Force: true},
			wantType:  "mp3",
			wantForce: true,
		},
		{
			name:           "explicit force kept for started extra format",
			in:             RecordSessionArg{Type: "mp4", Force: true},
			vars:           map[string]string{"wbt_record_session_path_started": "true"},
			wantType:       "mp4",
			wantForce:      true,
			wantStartedVar: "wbt_record_session_path_started",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			arg := tc.in
			arg.Normalize(&recordCall{})

			if arg.Type != tc.wantType {
				t.Fatalf("Type = %q, want %q", arg.Type, tc.wantType)
			}

			req := arg.ToRequest(func(key string) (string, bool) {
				v, ok := tc.vars[key]

				return v, ok
			})
			if req.Force != tc.wantForce {
				t.Fatalf("Force = %v, want %v", req.Force, tc.wantForce)
			}

			if req.StartedVar != tc.wantStartedVar {
				t.Fatalf("StartedVar = %q, want %q", req.StartedVar, tc.wantStartedVar)
			}
		})
	}
}
