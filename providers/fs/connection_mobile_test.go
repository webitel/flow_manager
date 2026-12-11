package fs

import (
	"sync"
	"testing"

	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/model"
	"github.com/webitel/flow_manager/providers/fs/eventsocket"
)

var initLogger sync.Once

// newConnection logs through the global logger, which a test has to set.
func newTestConnection(event *eventsocket.Event) *Connection {
	initLogger.Do(func() {
		wlog.InitGlobalLogger(wlog.NewLogger(&wlog.LoggerConfiguration{EnableConsole: false}))
	})

	return newConnection(nil, event)
}

func mobileEvent(extra map[string]any) *eventsocket.Event {
	h := map[string]any{
		HEADER_ID_NAME:                  "call-1",
		HEADER_DIRECTION_NAME:           "inbound",
		HEADER_DOMAIN_ID:                "1",
		HEADER_ORIGIN:                   originMobile,
		HEADER_SCHEMA_ID:                "44",
		HEADER_CHANNEL_DESTINATION_NAME: "mobile",
		"Caller-Caller-ID-Number":       "77",
		"Caller-Caller-ID-Name":         "77",
	}

	for k, v := range extra {
		if v == nil {
			delete(h, k)

			continue
		}

		h[k] = v
	}

	return &eventsocket.Event{Header: h}
}

// A call from the mobile bridge is routed to the schema it names, with a
// caller and a callee, which the router refuses a call without.
func TestMobileCall(t *testing.T) {
	c := newTestConnection(mobileEvent(nil))

	id := c.MobileSchemaId()
	if id == nil || *id != 44 {
		t.Fatalf("MobileSchemaId() = %v, want 44", id)
	}

	if f := c.From(); f == nil || f.Type != model.CallEndpointTypeDestination || f.Number != "77" {
		t.Errorf("From() = %+v", f)
	}

	if to := c.To(); to == nil || to.Type != model.CallEndpointTypeDestination || to.Number != "mobile" {
		t.Errorf("To() = %+v", to)
	}
}

// Only a call nothing else identifies is a mobile one: a schema header on
// a call from a gateway or a user, or without the origin OpenSIPS sets,
// routes nothing.
func TestNotAMobileCall(t *testing.T) {
	cases := map[string]map[string]any{
		"no origin":         {HEADER_ORIGIN: nil},
		"another origin":    {HEADER_ORIGIN: "request"},
		"outbound":          {HEADER_DIRECTION_NAME: "outbound"},
		"internal":          {HEADER_DIRECTION_NAME: "internal"},
		"from a gateway":    {HEADER_GATEWAY_ID: "287"},
		"from a user":       {HEADER_USER_ID: "12"},
		"no schema":         {HEADER_SCHEMA_ID: nil},
		"schema not number": {HEADER_SCHEMA_ID: "44; drop"},
		"schema zero":       {HEADER_SCHEMA_ID: "0"},
		"schema negative":   {HEADER_SCHEMA_ID: "-4"},
	}

	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			c := newTestConnection(mobileEvent(extra))

			if id := c.MobileSchemaId(); id != nil {
				t.Errorf("MobileSchemaId() = %d, want nil", *id)
			}
		})
	}
}
