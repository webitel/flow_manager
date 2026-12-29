package flow

import (
	"fmt"

	"github.com/robertkrimen/otto"
	"github.com/webitel/wlog"
)

func (f *Flow) initVm() {
	// The callbacks capture vm, not f.vm: after a js timeout the scope drops
	// its VM (dropVm) while the script may still be running on it.
	vm := otto.New()
	vm.Interrupt = make(chan func(), 1) // The buffer prevents blocking
	f.vm = vm

	err := vm.Set("_getChannelVar", func(call otto.FunctionCall) otto.Value {
		if f.Connection == nil {
			// error
			return otto.Value{}
		}

		v, _ := f.Connection.Get(call.Argument(0).String())
		res, err := vm.ToValue(v)
		if err != nil {
			return otto.Value{}
		}
		return res
	})
	if err != nil {
		wlog.Error(fmt.Sprintf("connection init VM error: %s", err.Error()))
	}

	err = vm.Set("_getGlobalVar", func(call otto.FunctionCall) otto.Value {
		if f.Connection == nil {
			// error
			return otto.Value{}
		}
		v := f.router.GlobalVariable(f.Connection, call.Argument(0).String())
		res, err := vm.ToValue(v)
		if err != nil {
			return otto.Value{}
		}
		return res
	})
	if err != nil {
		wlog.Error(fmt.Sprintf("connection init VM error: %s", err.Error()))
	}

	err = vm.Set("_LocalDateParameters", func(call otto.FunctionCall) otto.Value {
		t := f.Now()
		res, err := vm.ToValue([]int{t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second()})
		if err != nil {
			return otto.Value{}
		}

		return res
	})
	if err != nil {
		wlog.Error(fmt.Sprintf("connection init VM error: %s", err.Error()))
	}

}

func (f *Flow) GetVm() *otto.Otto {
	f.Lock()
	defer f.Unlock()

	if f.vm != nil {
		return f.vm
	}

	f.initVm()
	return f.vm
}

// dropVm detaches vm from the scope if it is still the scope's VM, so the
// next GetVm builds a fresh one. Used when a script timed out and keeps running
// on vm.
func (f *Flow) dropVm(vm *otto.Otto) {
	f.Lock()
	defer f.Unlock()

	if f.vm == vm {
		f.vm = nil
	}
}
