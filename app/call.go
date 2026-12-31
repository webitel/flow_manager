package app

import (
	"context"
	"sync"
	"time"

	"github.com/webitel/engine/pkg/discovery"
	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/model"
)

const (
	refreshMissedNotification = "refresh_missed"

	defaultIdleInterval = 600
	defaultIdleMaxAge   = 600
	idleCleanupTimeout  = time.Minute
)

/*
root@dev:/usr/local/bin# journalctl -t flow_manager | grep 2e5cb2b7-4bef-4ec2-907c-ddfde1b6a3e3
Nov 24 16:57:53 dev flow_manager[13448]: 2020-11-24T16:57:53.758+0200        debug        rabbit/client.go:150        call 2e5cb2b7-4bef-4ec2-907c-ddfde1b6a3e3 [hangup]
Nov 24 16:57:54 dev flow_manager[13448]: 2020-11-24T16:57:54.185+0200        debug        rabbit/client.go:150        call 2e5cb2b7-4bef-4ec2-907c-ddfde1b6a3e3 [ringing]
*/
type callWatcher struct {
	fm                 *FlowManager
	startOnce          sync.Once
	callHistoryWatcher *discovery.Watcher
	idleWatcher        *discovery.Watcher
}

func NewCallWatcher(fm *FlowManager) *callWatcher {
	return &callWatcher{
		fm: fm,
		// callTasks: NewPool(5, 10),
	}
}

func (c *callWatcher) Start() {
	c.startOnce.Do(func() {
		interval := c.fm.Config().CallHistorySettings.IdleInterval
		if interval <= 0 {
			interval = defaultIdleInterval
		}

		c.callHistoryWatcher = discovery.MakeWatcher("call-history", 1000, c.storeHangupCalls)
		c.idleWatcher = discovery.MakeWatcher("call-idle", interval*1000, c.deleteIdleCalls)

		go c.callHistoryWatcher.Start()
		go c.idleWatcher.Start()
	})
}

func (c *callWatcher) Stop() {
	if c.callHistoryWatcher != nil {
		c.callHistoryWatcher.Stop()
	}

	if c.idleWatcher != nil {
		c.idleWatcher.Stop()
	}
}

func (f *FlowManager) listenCallEvents(stop chan struct{}) {
	f.log.Info("listen call events...")
	defer f.log.Debug("stop listening call events...")

	for {
		select {
		case <-stop:
			return

		case c, ok := <-f.eventQueue.ConsumeCallEvent():
			if !ok {
				return
			}

			if c.DomainId == 0 && c.CallAction.Event != model.CallActionStatsName {
				f.log.Error("bad domain", wlog.Namespace("call"),
					wlog.Int64("domain_id", c.DomainId),
					wlog.String("call_id", c.Id),
					wlog.String("event_name", c.Event),
				)
				continue
			}

			// TODO POOL
			go f.handleCallAction(c)
		}
	}
}

func (f *FlowManager) handleCallAction(data model.CallActionData) {
	action := data.GetEvent()

	log := f.Log().With(
		wlog.Namespace("context"),
		wlog.String("call_id", data.Id),
		wlog.String("scope", "call"),
		wlog.String("event_name", data.Event),
	)

	switch call := action.(type) {
	case *model.CallActionRinging:
		if err := f.Store.Call().Save(call); err != nil {
			log.Error(err.Error())
		}
	case *model.CallActionBridge:
		if err := f.Store.Call().SetBridged(call); err != nil {
			log.Error(err.Error())
		}

	case *model.CallActionTranscript:
		if err := f.Store.Call().SaveTranscript(call); err != nil {
			log.Error(err.Error())
		}

	case *model.CallActionHeartbeat:
		if err := f.Store.Call().SetHeartbeat(call.Id); err != nil {
			log.Error(err.Error())
		}
	case *model.CallActionHangup:
		if call.CDR != nil && !*call.CDR {
			if err := f.Store.Call().Delete(call.Id); err != nil {
				log.Error(err.Error())
			}
		} else {
			if err := f.Store.Call().SetHangup(call); err != nil {
				log.Error(err.Error())
			}
		}
	case *model.CallActionMediaStats:
		err := f.Store.Call().SaveMediaStats(call)
		if err != nil {
			log.Error(err.Error())
		}
	case *model.CallActionProgress:
		if err := f.Store.Call().SaveProgress(f.ctx, call); err != nil {
			log.Error("saving progress into database", wlog.Err(err))
		}
	default:
		switch data.Event {
		case "eavesdrop", "dtmf", "update", "transcript":
			return
		}

		if err := f.Store.Call().SetState(&data.CallAction); err != nil {
			log.Error(err.Error())
		}
	}
}

func (c *callWatcher) storeHangupCalls() {
	timeout := time.Duration(c.fm.Config().CallHistorySettings.Timeout) * time.Second
	if timeout <= 0 {
		timeout = time.Minute
	}

	ctx, cancel := context.WithTimeout(c.fm.ctx, timeout)
	defer cancel()

	start := time.Now()

	missed, moved, err := c.fm.Store.Call().MoveToHistory(ctx)
	if err != nil {
		wlog.Error("moving ended calls to history", wlog.Err(err), wlog.String("duration", time.Since(start).String()))

		time.Sleep(time.Second * 5)

		return
	}

	if moved != 0 {
		wlog.Info("moved ended calls to history", wlog.Int("count", moved), wlog.String("duration", time.Since(start).String()))
	}

	for _, m := range missed {
		c.fm.NotificationMissedCalls(m)
	}
}

func (c *callWatcher) deleteIdleCalls() {
	maxAge := c.fm.Config().CallHistorySettings.IdleMaxAge
	if maxAge <= 0 {
		maxAge = defaultIdleMaxAge
	}

	ctx, cancel := context.WithTimeout(c.fm.ctx, idleCleanupTimeout)
	defer cancel()

	deleted, err := c.fm.Store.Call().DeleteIdle(ctx, maxAge)
	if err != nil {
		wlog.Error("deleting idle calls", wlog.Err(err))

		return
	}

	if deleted != 0 {
		wlog.Info("deleted idle calls", wlog.Int("count", deleted))
	}
}

func (c *FlowManager) UpdateCallFrom(id string, name, number, destination *string) *model.AppError {
	return c.Store.Call().UpdateFrom(id, name, number, destination)
}

func (c *FlowManager) LastBridgedCall(domainId int64, number, hours string, dialer, inbound, outbound *string, queueIds []int, mapRes model.Variables) (model.Variables, *model.AppError) {
	return c.Store.Call().LastBridged(domainId, number, hours, dialer, inbound, outbound, queueIds, mapRes)
}

func (c *FlowManager) SetCallUserId(domainId int64, id string, userId int64) *model.AppError {
	return c.Store.Call().SetUserId(domainId, id, userId)
}

func (f *FlowManager) SetBlindTransferNumber(domainId int64, callId, destination string) *model.AppError {
	return f.Store.Call().SetBlindTransfer(domainId, callId, destination)
}

func (f *FlowManager) CallSetContactId(domainId int64, callId string, contactId int64) *model.AppError {
	return f.Store.Call().SetContactId(domainId, callId, contactId)
}

// CallSetContactIDIfEmpty binds the contact only to a call without one.
func (f *FlowManager) CallSetContactIDIfEmpty(domainID int64, callID string, contactID int64) (set, found bool, appErr *model.AppError) {
	return f.Store.Call().SetContactIDIfEmpty(domainID, callID, contactID)
}

// CallContactCandidates returns the call's identification candidates.
func (f *FlowManager) CallContactCandidates(domainID int64, callID string) ([]byte, *model.AppError) {
	return f.Store.Call().ContactCandidates(domainID, callID)
}

// CallSetContactCandidates stores the call's identification candidates and
// the duplicate record of two or more verified ones.
func (f *FlowManager) CallSetContactCandidates(domainID int64, callID string, candidates, duplicate []byte, onlyIfAbsent bool) (bool, *model.AppError) {
	return f.Store.Call().SetContactCandidates(domainID, callID, candidates, duplicate, onlyIfAbsent)
}

func (f *FlowManager) StoreCallVariables(id string, vars map[string]string) *model.AppError {
	if len(vars) == 0 {
		return nil
	}

	cv := make(model.CallVariables)
	for k, v := range vars {
		cv[k] = v
	}

	return f.Store.Call().SetVariables(id, &cv)
}
