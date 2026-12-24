package call

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/lib/pq"
	"github.com/webitel/flow_manager/flow"
	"github.com/webitel/flow_manager/model"
	"github.com/webitel/webitel-go-kit/pkg/logging/redact"
	"github.com/webitel/wlog"
)

type EndpointVariableArgs struct {
	Type       string              `json:"type"`
	Name       *string             `json:"name"`
	Gateway    *model.SearchEntity `json:"gateway"`
	Id         *int                `json:"id"`
	Idle       bool                `json:"idle"`
	Parameters model.Variables     `json:"parameters"`
}

type BridgeArgs struct {
	Strategy     string                 `json:"strategy"`
	SendOnAnswer string                 `json:"sendOnAnswer"`
	Codecs       []string               `json:"codecs"`
	Parameters   model.Variables        `json:"parameters"`
	Endpoints    []EndpointVariableArgs `json:"endpoints"`
	Bridged      []interface{}          `json:"bridged"`
}

func (r *Router) bridge(ctx context.Context, scope *flow.Flow, call model.Call, args interface{}) (model.Response, *model.AppError) {
	var props map[string]interface{}
	var ok bool
	var endpoints model.Applications
	var err *model.AppError

	if props, ok = args.(map[string]interface{}); !ok {
		return model.CallResponseError, model.NewAppError("Bridge", "call.bridge.valid.args", nil, "bad arguments", http.StatusBadRequest)
	}

	if _, ok = props["endpoints"]; !ok {
		return model.CallResponseError, model.NewAppError("Bridge", "call.bridge.valid.endpoints", nil, "bad arguments", http.StatusBadRequest)
	}

	endpoints, err = replaceBridgeRequest(call.(model.Connection), props["endpoints"])
	if err != nil {
		return model.CallResponseError, model.NewAppError("Bridge", "call.bridge.valid.endpoints", nil, err.Error(), http.StatusBadRequest)
	}

	if len(endpoints) == 0 {
		return model.CallResponseError, model.NewAppError("Bridge", "call.bridge.valid.endpoints", nil, "bad arguments", http.StatusBadRequest)
	}

	codecs, _ := getArrayStringFromMap("codecs", props)
	for i := range codecs {
		codecs[i] = call.ParseText(codecs[i])
	}

	vars, err := r.bridgeVariables(scope, call, props)
	if err != nil {
		return model.CallResponseError, err
	}

	var e []*model.Endpoint
	e, err = getRemoteEndpoints(ctx, r, call, endpoints)
	if err != nil {
		return model.CallResponseError, err
	}

	t := call.GetVariable("variable_transfer_history")
	var br chan struct{} = nil

	if hookApps, ok := props["bridged"].([]interface{}); ok {
		br = make(chan struct{})
		go func() {
			select {
			case _, ok := <-br:
				if ok {
					go flow.Route(ctx, scope.Fork("hook-bridged", flow.ArrInterfaceToArrayApplication(hookApps)), r)
				}
			}
		}()
	}

	pickup := getStringValueFromMap("pickup", props, "")
	if pickup != "" {
		pickup = call.ParseText(pickup)
	}

	res, err := call.Bridge(ctx, call, getStringValueFromMap("strategy", props, ""), vars, e, codecs, br, pickup)
	if err != nil {
		return res, err
	}

	if t != call.GetVariable("variable_transfer_history") && (call.GetVariable("variable_hangup_after_bridge") == "" || call.GetVariable("variable_hangup_after_bridge") == "true") {
		scope.SetCancel()
	}

	//TODO variable_last_bridge_hangup_cause variable_bridge_hangup_cause
	if (call.GetVariable("variable_bridge_hangup_cause") == "NORMAL_CLEARING" || call.GetVariable("variable_last_bridge_hangup_cause") == "NORMAL_CLEARING") && call.GetVariable("variable_hangup_after_bridge") == "true" {
		scope.SetCancel()
	}

	//TODO
	if call.GetVariable("variable_last_bridge_hangup_cause") == "ORIGINATOR_CANCEL" &&
		call.GetVariable("variable_originate_disposition") == "ORIGINATOR_CANCEL" &&
		call.GetVariable("variable_sip_redirect_dialstring") != "" &&
		call.GetVariable("variable_webitel_detect_redirect") != "false" {
		call.Log().Debug("detect sip redirect to " + call.GetVariable("variable_sip_redirect_dialstring") + ", break this route")
		scope.SetCancel()
	}

	return model.CallResponseOK, nil
}

// bridgeVariables returns the variables for all endpoints of a bridge.
func (r *Router) bridgeVariables(scope *flow.Flow, call model.Call, props map[string]any) (map[string]string, *model.AppError) {
	vars := map[string]string{
		model.CallVariableSchemaIds: strconv.Itoa(scope.SchemaId()),
	}

	if sendOnAnswer, ok := props["sendOnAnswer"].(string); ok {
		vars["execute_on_answer"] = "send_dtmf " + strings.ReplaceAll(call.ParseText(sendOnAnswer), "'", "")
	}

	if _, ok := props["parameters"].(map[string]any); !ok {
		return vars, nil
	}

	var parameters model.Variables
	if err := r.Decode(scope, props["parameters"], &parameters); err != nil {
		return nil, err
	}

	for k, v := range parameters {
		vars[k] = fmt.Sprintf("%v", v)
		if redact.IsSecretName(k) {
			model.Hide(call, k, vars[k])
		}
	}

	return vars, nil
}

func getRemoteEndpoints(ctx context.Context, r *Router, call model.Call, endpoints model.Applications) ([]*model.Endpoint, *model.AppError) {
	length := len(endpoints)
	endp, err := r.fm.Store.Endpoint().Get(int64(call.DomainId()), "NAME", "NUMBER", endpoints)
	if err != nil {
		return nil, err
	}

	for key, e := range endp {
		if key > length {
			break
		}

		switch e.TypeName {
		case "gateway":
			if e.Destination != nil {
				e.Number = model.NewString(getStringValueFromMap("dialString", endpoints[key], ""))
				e.Name = model.NewString(getStringValueFromMap("displayName", endpoints[key], *e.Number))
				e.Destination = model.NewString(fmt.Sprintf("%s@%s", *e.Number, *e.Destination))
			}

			e.Variables = getVars(endpoints[key], e.Variables)

		case "im":
			resolveImEndpoint(ctx, r, call, e, endpoints[key])
			e.Variables = getVars(endpoints[key], e.Variables)

		case "user":
			e.Variables = getVars(endpoints[key], e.Variables)
			if e.HasPush != nil && *e.HasPush {
				e.Variables = append(e.Variables, "execute_on_originate=wbt_send_hook")
			}
			var tmp string
			tmp = call.GetVariable("variable_wbt_contact_id")
			if tmp != "" {
				if !(call.UserId() > 0 && call.Direction() == model.CallDirectionOutbound) {
					e.Variables = append(e.Variables, fmt.Sprintf("wbt_contact_id=%s", tmp))
				}
			}
			tmp = call.GetVariable("variable_wbt_hide_contact")
			if tmp != "" {
				e.Variables = append(e.Variables, fmt.Sprintf("wbt_hide_contact=%s", tmp))
			}
			//if e.Destination != nil {
			//e.Destination = model.NewString(fmt.Sprintf("%s@%s", *e.Destination, call.DomainName()))
			//}
		default:
			call.Log().Warn(fmt.Sprintf("call %s skip bridge endpoint %v - unknown type ", call.Id(), e))
		}

		hideSecrets(call, e.Variables)
	}

	return endp, nil
}

// resolveImEndpoint fills the IM endpoint with the SIP route from im-account-service.
// The IM contact id is taken from endpoint "extension" (or "id").
func resolveImEndpoint(ctx context.Context, r *Router, call model.Call, e *model.Endpoint, src model.ApplicationObject) {
	id := getStringValueFromMap("extension", src, "")
	if id == "" {
		id = getStringValueFromMap("id", src, "")
	}

	resolver := r.fm.ImVoip()
	if id == "" || resolver == nil {
		e.HangupCause = "UNALLOCATED_NUMBER"
		return
	}

	contact, err := resolver.GetVoipContact(ctx, int64(call.DomainId()), id, imVoipCaller(call))
	if err != nil {
		call.Log().Error("resolve im endpoint "+id+": "+err.Error(), wlog.Err(err))
		e.HangupCause = "DESTINATION_OUT_OF_ORDER"
		return
	}

	if contact == nil {
		e.HangupCause = "UNALLOCATED_NUMBER"
		return
	}

	if contact.HangupCause != "" {
		e.HangupCause = contact.HangupCause
		return
	}

	name := contact.Name
	if name == "" {
		name = contact.Id
	}

	e.Destination = model.NewString(contact.Destination())
	e.Name = model.NewString(name)
	e.Number = model.NewString(contact.Id)
	e.Variables = append(e.Variables,
		"sip_h_X-Webitel-Direction=internal",
		fmt.Sprintf("sip_h_X-Webitel-Domain-Id=%d", call.DomainId()),
		"effective_callee_id_name="+name,
		"effective_callee_id_number="+contact.Id,
	)
	for k, v := range contact.Variables {
		e.Variables = append(e.Variables, k+"="+v)
	}
}

func replaceBridgeRequest(c model.Connection, arr interface{}) (model.Applications, *model.AppError) {
	data, err := json.Marshal(arr)
	var res model.Applications
	if err != nil {
		return nil, model.NewAppError("Bridge", "call.bridge.valid.endpoints", nil, "bad arguments", http.StatusBadRequest)
	}

	if err = json.Unmarshal(data, &res); err != nil {
		return nil, model.NewAppError("Bridge", "call.bridge.valid.endpoints", nil, "bad arguments", http.StatusBadRequest)
	}

	for i, endpoint := range res {
		res[i] = parseMap(c, endpoint)
	}

	return res, nil
}

// parseTexts fills the variables in every string of v, a decoded JSON value.
func parseTexts(c model.Connection, v any) any {
	switch v := v.(type) {
	case string:
		return c.ParseText(v)
	case []any:
		for i := range v {
			v[i] = parseTexts(c, v[i])
		}
	case map[string]any:
		return parseMap(c, v)
	}

	return v
}

func parseMap(c model.Connection, src map[string]any) map[string]any {
	res := make(map[string]any, len(src))
	for name, v := range src {
		res[c.ParseText(name)] = parseTexts(c, v)
	}

	return res
}

func getArrayStringFromMap(name string, params map[string]interface{}) (res []string, ok bool) {
	var tmp []interface{}
	var i interface{}

	if _, ok = params[name]; !ok {
		return
	}

	if tmp, ok = params[name].([]interface{}); !ok {
		return
	}

	for _, i = range tmp {
		if _, ok = i.(string); ok {
			res = append(res, i.(string))
		}
	}
	ok = true
	return
}

func getVars(src model.ApplicationObject, res pq.StringArray) pq.StringArray {
	if v, ok := src["parameters"].(map[string]interface{}); ok {
		for k, vv := range v {
			res = append(res, fmt.Sprintf("%s=%v", k, vv))
		}
	}

	return res
}

// hideSecrets hides the values of variables, a list of name=value, with secret names in the logs of call.
func hideSecrets(call model.Call, variables []string) {
	for _, v := range variables {
		if name, value, _ := strings.Cut(v, "="); redact.IsSecretName(name) {
			model.Hide(call, name, value)
		}
	}
}
