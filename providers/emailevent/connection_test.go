package emailevent

import (
	"context"
	"strings"
	"testing"

	"github.com/webitel/wlog"
)

var testLog = wlog.NewLogger(&wlog.LoggerConfiguration{})

func TestConnectionVariables(t *testing.T) {
	event, err := Decode([]byte(`{
  "event_id": "0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60", "event_type": "email.message.inbound",
  "schema_version": 1, "domain_id": 1, "profile_id": 2, "flow_id": 3, "thread_id": 4, "message_id": 5,
  "snapshot": {
    "internet_message_id": "<m@example.com>", "in_reply_to": "<p@example.com>", "subject": "Hi",
    "message_kind": "regular", "thread_kind": "regular", "contact_id": 6,
    "from": [{"address": "a@example.com", "name": "A"}],
    "to": [{"address": "b@example.com", "name": "B"}, {"address": "c@example.com", "name": ""}],
    "body_text": "text", "body_text_truncated": true, "to_truncated": true, "attachments_truncated": true,
    "attachments": [{"id": 7, "name": "f.pdf", "size": 8, "mime": "application/pdf", "view_name": null, "channel": "mail"}],
    "unknown": "ignored"
  }
}`))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	conn := NewConnection(context.Background(), "flow-1", event, testLog)
	vars := conn.Variables()
	want := map[string]string{
		"message_id": "<m@example.com>", "in_reply_to": "<p@example.com>", "subject": "Hi",
		"from": "a@example.com", "to": "b@example.com,c@example.com", "cc": "", "body": "text",
		"attachments":    `[{"id":7,"name":"f.pdf","size":8,"mime":"application/pdf","view_name":null,"server":"","channel":"mail"}]`,
		"wbt_contact_id": "6", "email_event_id": "0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60",
		"email_profile_id": "2", "email_thread_id": "4", "email_message_id": "5", "body_truncated": "true",
		"from_truncated": "false", "sender_truncated": "false", "reply_to_truncated": "false", "to_truncated": "true",
		"cc_truncated": "false", "attachments_truncated": "true",
	}
	for name, value := range want {
		if vars[name] != value {
			t.Errorf("%s = %q, want %q", name, vars[name], value)
		}
	}
	for _, name := range []string{"id", "body_html"} {
		if _, ok := vars[name]; ok {
			t.Errorf("%s must not be set", name)
		}
	}
	if value := conn.ParseText("${id}"); value != "" {
		t.Errorf("${id} = %q, want empty", value)
	}
}

func TestConnectionMissingVariable(t *testing.T) {
	flowId := int64(1)
	conn := NewConnection(context.Background(), "flow-1", &InboundMessage{FlowId: &flowId}, testLog)
	defer conn.Close()
	for _, name := range []string{"missing", "missing.path"} {
		if value, ok := conn.Get(name); value != "" || ok {
			t.Fatalf("Get(%q) = %q, %v", name, value, ok)
		}
		if value := conn.ParseText("before${" + name + "}after"); value != "beforeafter" {
			t.Fatalf("ParseText(%q) = %q", name, value)
		}
	}
	if value, ok := conn.Get("from"); value != "" || !ok {
		t.Fatalf("existing empty variable: %q, %v", value, ok)
	}
}

func TestConnectionInitialFromAddress(t *testing.T) {
	for _, tc := range []struct {
		snapshot string
		want     string
	}{
		{snapshot: `{"from":[{"address":" Customer@Example.COM "},{"address":"other@example.com"}]}`, want: "customer@example.com"},
		{snapshot: `{"from":[]}`},
		{snapshot: `{"from":[{"address":""},{"address":"other@example.com"}]}`},
		{snapshot: `{"from":[{"address":"not-an-address"}]}`},
		{snapshot: `{"from":[{"address":"name <a@example.com>"}]}`},
		{snapshot: `{"from":[{"address":"a@example.com"}],"from_truncated":true}`, want: "a@example.com"},
		{snapshot: `{"from":[{"address":"` + strings.Repeat("a", 243) + `@example.com"}],"from_truncated":true}`},
	} {
		t.Run(tc.snapshot, func(t *testing.T) {
			event, err := Decode([]byte(`{"event_id":"0199b2a4-3c4e-7a10-8f2e-1b2c3d4e5f60","event_type":"email.message.inbound","schema_version":1,"domain_id":1,"profile_id":2,"flow_id":3,"thread_id":4,"message_id":5,"snapshot":` + tc.snapshot[:len(tc.snapshot)-1] + `,"message_kind":"regular","thread_kind":"regular"}}`))
			if err != nil {
				t.Fatal(err)
			}
			conn := NewConnection(context.Background(), "flow-1", event, testLog)
			defer conn.Close()
			conn.Set(context.Background(), map[string]any{"from": "changed@example.com"})
			if len(event.Snapshot.From) > 0 {
				event.Snapshot.From[0].Address = "mutated@example.com"
			}
			if conn.InitialFromAddress() != tc.want {
				t.Fatalf("initial From = %q, want %q", conn.InitialFromAddress(), tc.want)
			}
		})
	}
}
