package call

import "testing"

func TestRecordSessionArgToRequest(t *testing.T) {
	tests := []struct {
		name          string
		in            RecordSessionArg
		vars          map[string]string
		wantType      string
		wantForce     bool
		wantFormatVar string
	}{
		{
			name:          "extra format forced first time",
			in:            RecordSessionArg{Type: "mp4"},
			wantType:      "mp4",
			wantForce:     true,
			wantFormatVar: "wbt_record_session_format_mp4",
		},
		{
			name:          "extra format already started",
			in:            RecordSessionArg{Type: "mp4"},
			vars:          map[string]string{"wbt_record_session_format_mp4": "true"},
			wantType:      "mp4",
			wantForce:     false,
			wantFormatVar: "wbt_record_session_format_mp4",
		},
		{
			name:          "extra format normalized for var",
			in:            RecordSessionArg{Type: " MP4 "},
			wantType:      " MP4 ",
			wantForce:     true,
			wantFormatVar: "wbt_record_session_format_mp4",
		},
		{
			name:          "other extra format started separately",
			in:            RecordSessionArg{Type: "wav"},
			vars:          map[string]string{"wbt_record_session_format_mp4": "true"},
			wantType:      "wav",
			wantForce:     true,
			wantFormatVar: "wbt_record_session_format_wav",
		},
		{
			name:     "default format keeps dedupe",
			in:       RecordSessionArg{Type: "mp3"},
			wantType: "mp3",
		},
		{
			name:     "empty format defaults to mp3",
			in:       RecordSessionArg{},
			wantType: defaultRecordSessionFormat,
		},
		{
			name:      "explicit force kept for default format",
			in:        RecordSessionArg{Type: "mp3", Force: true},
			wantType:  "mp3",
			wantForce: true,
		},
		{
			name:          "explicit force kept for started extra format",
			in:            RecordSessionArg{Type: "mp4", Force: true},
			vars:          map[string]string{"wbt_record_session_format_mp4": "true"},
			wantType:      "mp4",
			wantForce:     true,
			wantFormatVar: "wbt_record_session_format_mp4",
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

			if req.FormatVar != tc.wantFormatVar {
				t.Fatalf("FormatVar = %q, want %q", req.FormatVar, tc.wantFormatVar)
			}
		})
	}
}
