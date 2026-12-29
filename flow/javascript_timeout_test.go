package flow

import (
	"testing"
	"time"

	"github.com/webitel/flow_manager/model"
)

// TestJsTimeoutDetachesVm pins the "panic: timeout [recovered, repanicked]"
// crash: after a js step timed out, the next if/while/math/string ran on the
// same VM while the script still ran there, and the interrupt meant for the
// script fired in that step. The scope must hand out a fresh VM instead.
func TestJsTimeoutDetachesVm(t *testing.T) {
	scope := &Flow{}
	before := scope.GetVm()

	args := model.ApplicationObject{"data": "while (true) {}", "setVar": "res"}
	if _, err := new(router).Js(t.Context(), scope, nil, args); err == nil {
		t.Fatal("Js() error = nil; want a timeout")
	}

	after := scope.GetVm()
	if after == before {
		t.Fatal("scope kept the VM the timed-out script runs on")
	}
	if _, err := after.Run(`_result = 1 == 1`); err != nil {
		t.Fatalf("Run() on the fresh VM: %v", err)
	}

	// A second timeout in the same scope must not block on a full Interrupt.
	done := make(chan struct{})
	go func() {
		new(router).Js(t.Context(), scope, nil, args)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("second js timeout blocked")
	}
}
