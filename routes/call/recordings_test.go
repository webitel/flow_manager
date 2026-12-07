package call

import "testing"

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
			arg.Normalize()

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
