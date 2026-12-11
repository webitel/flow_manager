//go:build integration

package cc

import (
	"testing"
)

func Test(t *testing.T) {
	t.Log("CC")

	cc := NewCCManager("10.9.8.111:8500", nil)
	cc.Start()
	cc.Agent().Pause(1, 12, "", 14)
	defer cc.Stop()
}
