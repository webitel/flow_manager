package call

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/app"
	"github.com/webitel/flow_manager/flow"
	"github.com/webitel/flow_manager/model"
)

type Router struct {
	fm               *app.FlowManager
	apps             flow.ApplicationHandlers
	disconnectedApps flow.ApplicationHandlers
}

func Init(fm *app.FlowManager, fr flow.Router) {
	var router = &Router{
		fm: fm,
	}

	router.disconnectedApps = fr.Handlers()

	router.apps = flow.UnionApplicationMap(
		router.disconnectedApps,
		ApplicationsHandlers(router),
	)

	fm.CallRouter = router
}

func (r *Router) AddApplications(apps flow.ApplicationHandlers) flow.Handler {
	r2 := *r
	r2.apps = maps.Clone(r.apps)

	for k, v := range apps {
		r2.apps[k] = v
	}

	return &r2
}

func (r *Router) GlobalVariable(conn model.Connection, name string) string {
	return r.fm.SchemaVariable(context.TODO(), conn, name)
}

func (r *Router) Handlers() flow.ApplicationHandlers {
	return r.apps
}

func (r *Router) ToRequired(call model.Call, in *model.CallEndpoint) *model.CallEndpoint {
	if in == nil {
		call.Log().Error("not found TO")
		if _, err := call.HangupAppErr(call.Context()); err != nil {
			call.Log().Err(err)
		}
		return nil
	} else {
		return in
	}
}

// imInboundSchema routes a call placed from an IM client: such a call goes only to an IM contact,
// never to the default dialplan. The destination is resolved by im-account-service
// and the voice flow of the called bot handles the call.
// ok=false - not an IM call, route it as before ;
// ok=true, schemaId=0 - the call was declined and hung up.
func (r *Router) imInboundSchema(call *callParser) (schemaId int, ok bool) {
	from := call.From()
	if from == nil || from.Type != model.CallEndpointTypeIM || call.GetVariable("variable_transfer_history") != "" {
		return 0, false
	}

	cause, reason := "", ""
	resolver := r.fm.ImVoip()
	if resolver != nil {
		setImCallerName(call, resolver, from)
	}

	if resolver == nil {
		call.Log().Error("im call to " + call.Destination() + ": im voip resolver is not configured")
		cause = "SERVICE_UNAVAILABLE"
	} else if contact, err := resolver.GetVoipContact(call.Context(), int64(call.DomainId()), call.Destination(), imVoipCaller(call)); err != nil {
		call.Log().Error("resolve im destination "+call.Destination()+": "+err.Error(), wlog.Err(err))
		cause = "SERVICE_UNAVAILABLE"
	} else if contact == nil {
		cause = "UNALLOCATED_NUMBER"
	} else if contact.HangupCause != "" {
		cause = contact.HangupCause
		reason = contact.Decline
	} else if contact.BotFlowId <= 0 {
		// TODO calls to IM users (not bots)
		cause = "NO_ROUTE_DESTINATION"
	} else {
		return int(contact.BotFlowId), true
	}

	call.Log().Info("im call to "+call.Destination()+" declined: "+cause, wlog.String("reason", reason))
	if _, err := call.Hangup(call.Context(), cause); err != nil {
		call.Log().Err(err)
	}

	return 0, true
}

// imVoipSessionHeader is the SIP authenticated device session (im_account.session.id) of the IM caller ;
// set by OpenSIPS on calls from IM clients and dropped from any other source.
const imVoipSessionHeader = "variable_sip_h_X-Webitel-Session-Id"

// imVoipCaller is the caller identity of the call to resolve the IM voip contacts from:
// the device session (OpenSIPS header) when given, else the caller IM contact id (SIP From user) ;
// nil - not an IM call: the contacts are resolved for lookup only (declined).
// TODO: [bot] and [webitel] user callers by the IM contact id.
func imVoipCaller(call model.Call) *model.ImVoipPeer {
	from := call.From()
	if from == nil || from.Type != model.CallEndpointTypeIM {
		return nil
	}

	if sid := call.GetVariable(imVoipSessionHeader); sid != "" {
		return &model.ImVoipPeer{SessionId: sid}
	}

	if from.Number != "" {
		return &model.ImVoipPeer{Id: from.Number}
	}

	return nil
}

// setImCallerName sets the caller name of the IM call from the caller's IM contact.
func setImCallerName(call *callParser, resolver model.ImVoipResolver, from *model.CallEndpoint) {
	if from.Number == "" {
		return
	}

	caller, err := resolver.GetVoipContact(call.Context(), int64(call.DomainId()), from.Number, nil)
	if err != nil {
		call.Log().Error("resolve im caller "+from.Number+": "+err.Error(), wlog.Err(err))
		return
	}

	if caller == nil || caller.Name == "" || caller.Name == from.Name {
		return
	}

	if _, err = call.UpdateCid(call.Context(), &caller.Name, nil, nil); err != nil {
		call.Log().Err(err)
	}
}

func (r *Router) Handle(conn model.Connection) *model.AppError {
	go r.handle(conn)

	return nil
}

func (e *Router) notFoundRoute(call model.Call) {
	call.Log().Debug("not found route schema")
	if _, err := call.HangupNoRoute(call.Context()); err != nil {
		call.Log().Err(err)
	}
}

func (r *Router) handle(conn model.Connection) {
	call := &callParser{
		Call: conn.(model.Call),
	}

	var routing *model.Routing
	var err *model.AppError

	queueId := call.IVRQueueId()
	transferSchemaId := call.TransferSchemaId()
	transferQueueId := call.TransferQueueId()
	transferAgentId := call.TransferAgentId()
	isTransfer := call.IsTransfer()

	// TODO WTEL-4370
	ccXfer := strings.HasSuffix(call.GetVariable("variable_transfer_history"),
		fmt.Sprintf(":bl_xfer:%s/default/XML", call.Destination())) && call.GetVariable("variable_cc_app_id") != ""

	if transferSchemaId != nil && isTransfer {
		routing, err = r.fm.SearchTransferredRouting(call.DomainId(), *transferSchemaId)
	} else if transferQueueId != 0 && isTransfer {
		call.Log().Info("transfer from: " + call.From().String() + " to queue_id ")
		routing, _ = r.fm.TransferQueueRouting(call.DomainId(), transferQueueId)

	} else if transferAgentId != 0 && isTransfer {
		call.Log().Info("transfer from: " + call.From().String() + " to agent_id ")
		routing, _ = r.fm.TransferAgentRouting(call.DomainId(), transferAgentId)

	} else if schemaId, ok := r.imInboundSchema(call); ok {
		if schemaId == 0 {
			return
		}
		call.Log().Info(fmt.Sprintf("im call from: %s to bot %s schema %d", call.From().String(), call.Destination(), schemaId))
		routing, err = r.fm.SearchTransferredRouting(call.DomainId(), schemaId)
	} else if isTransfer && queueId == nil && (ccXfer || !call.IsOriginateRequest()) {
		call.Log().Info("transfer from: " + call.From().String() + " to destination " + call.Destination())
		if routing, err = r.fm.SearchOutboundToDestinationRouting(call.DomainId(), call.Destination()); err == nil {
			call.outboundVars, err = getOutboundReg(routing.SourceData, call.Destination())
		}
		if call.Direction() == model.CallDirectionInbound {
			call.SetTransferFromId()
		}

		r.fm.SetBlindTransferNumber(call.DomainId(), call.Id(), call.Destination())
	} else if queueId != nil {
		call.Log().Info("ivr from: " + call.From().String() + " to destination " + call.Destination())

		routing, err = r.fm.SearchOutboundFromQueueRouting(call.DomainId(), *queueId)

	} else if mobileSchemaId := call.MobileSchemaId(); mobileSchemaId != nil {
		// After the transfer branches on purpose: the header stays on the
		// channel, and a mobile call an operator transfers is routed as a
		// transfer, not back into its first schema.
		call.Log().Info(fmt.Sprintf("mobile call from: %s to schema %d", call.From().String(), *mobileSchemaId))
		routing, err = r.fm.SearchTransferredRouting(call.DomainId(), *mobileSchemaId)
	} else {
		from := call.From()
		if from == nil {
			call.Log().Error("not allowed call: from is empty")
			if _, err = call.HangupAppErr(call.Context()); err != nil {
				call.Log().Err(err)
			}

			return
		}
		call.Log().Info("call from: " + call.From().String() + " to: " + call.To().String() + ", destination: " + call.Destination())

		switch call.Direction() {
		case model.CallDirectionInbound:
			var to *model.CallEndpoint
			to = r.ToRequired(call, call.To())
			if to == nil {

				return
			}

			switch from.Type {
			case model.CallEndpointTypeDestination:
				if id := to.IntId(); id == nil {
					if _, err = call.HangupNoRoute(call.Context()); err != nil {
						call.Log().Err(err)
					}

					return
				} else {
					routing, err = r.fm.GetRoutingFromDestToGateway(call.DomainId(), *id)
				}

			}
		case model.CallDirectionOutbound:
			switch from.Type {
			case model.CallEndpointTypeUser:
				if routing, err = r.fm.SearchOutboundToDestinationRouting(call.DomainId(), call.Destination()); err == nil {
					call.outboundVars, err = getOutboundReg(routing.SourceData, call.Destination())
				}
			}

		default:
			err = model.NewAppError("Call.Handle", "call.router.valid.direction", nil, fmt.Sprintf("no handler direction %s", call.Direction()), http.StatusInternalServerError)
		}
	}

	autoLink, _ := r.fm.GetSystemSettings(conn.Context(), conn.DomainId(), model.SysAutoLinkCallToContact)
	if autoLink.BoolValue {
		r.linkContact(call)
	}

	if err != nil {
		if err == model.ErrNotFoundRoute {
			r.notFoundRoute(call)
		} else {
			call.Log().Err(err)
			if _, err = call.HangupAppErr(call.Context()); err != nil {
				call.Log().Err(err)
			}
		}

		return
	}

	if routing == nil {
		r.notFoundRoute(call)

		return
	}

	if recordAll, rerr := r.fm.RecordAllCalls(conn.Context(), conn.DomainId()); rerr != nil {
		call.Log().Error("fetching record all calls system setting", wlog.Err(rerr))
	} else if recordAll {
		if rerr = r.startRecordAllCalls(call.Context(), call); rerr != nil {
			call.Log().Error("record all calls system setting starting record session", wlog.Err(rerr))
		}
	}

	call.timezoneName = routing.TimezoneName
	call.SetDomainName(routing.DomainName) //fixme
	i := flow.New(r, flow.Config{
		SchemaId: routing.SchemaId,
		Name:     routing.Schema.Name,
		Schema:   routing.Schema.Schema,
		Handler:  r,
		Conn:     call,
		Timezone: routing.TimezoneName,
	})
	if err = call.SetSchemaId(i.SchemaId()); err != nil {
		call.Log().Err(err)
	}

	if meeting := call.MeetingId(); meeting != "" {
		var vars map[string]string
		vars, err = r.fm.Meeting().GetMeeting(call.Context(), meeting)
		if err != nil {
			call.Log().Error(err.Error(), wlog.Err(err))
		} else {
			call.Set(call.Context(), model.VariablesFromStringMap(vars))
		}
	}

	flow.Route(conn.Context(), i, r)
	<-conn.Context().Done()

	if d, err := i.TriggerScope(flow.TriggerDisconnected); err == nil {
		call.ClearExportVariables()

		//TODO config
		ctxDisc, cn := context.WithDeadline(context.Background(), time.Now().Add(60*time.Second))
		flow.Route(ctxDisc, d, r)
		cn()
		r.fm.StoreCallVariables(call.Id(), call.DumpExportVariables())
	}

	r.fm.StoreLog(i.SchemaId(), conn.Id(), i.Logs())

}
