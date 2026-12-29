package flow

import (
	"testing"
	"time"

	"github.com/webitel/flow_manager/model"
)

// TestDoRecoversPanic: a step that panics fails with an error instead of
// taking the process down with every call in it.
func TestDoRecoversPanic(t *testing.T) {
	select {
	case res := <-Do(func(*model.Result) { panic("boom") }):
		if res.Err == nil {
			t.Fatal("Do() result has no error after a panic")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Do() sent no result after a panic")
	}
}
