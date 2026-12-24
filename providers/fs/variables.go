package fs

import (
	"fmt"
	"strings"

	"github.com/webitel/flow_manager/model"
)

const (
	exportedPrefix         = "usr_"
	exportedVariablePrefix = "variable_" + exportedPrefix
)

func resolveExportVariables(vars map[string]any) []string {
	if len(vars) == 0 {
		return nil
	}

	var result []string

	for k := range vars {
		if strings.HasPrefix(k, exportedVariablePrefix) {
			result = append(result, strings.TrimPrefix(k, exportedVariablePrefix))
		}
	}

	return result
}

// template is a value with variables that FreeSWITCH fills in, such as $${cdr_url}.
// Only the service may write them: clean the call data with model.CleanVariable.
type template string

// variableValue returns v as text for FreeSWITCH. In everything but a template ${name} stays text.
func variableValue(v any) string {
	if t, ok := v.(template); ok {
		return string(t)
	}

	return model.CleanVariable(fmt.Sprintf("%v", v))
}

// multisetArg returns the argument of the multiset application for vars.
func multisetArg(pref string, vars model.Variables) template {
	var b strings.Builder

	b.WriteString("^^")

	for k, v := range vars {
		fmt.Fprintf(&b, `~'%s'=%s`, model.EscapeMultisetName(model.CleanVariable(pref+k)), model.EscapeMultisetValue(variableValue(v)))
	}

	return template(b.String())
}

// FIXME ...
var mapVariables = map[string]string{
	"state":        "Channel-State",
	"state_number": "Channel-State-Number",
	"channel_name": "Channel-Name",
	"uuid":         "Unique-ID",
	"direction":    "Call-Direction",
	//"state": "Answer-State",  // TODO WTF ??? https://freeswitch.org/confluence/display/FREESWITCH/Channel+Variables
	"read_codec":         "Channel-Read-Codec-Name",
	"read_rate":          "Channel-Read-Codec-Rate",
	"write_codec":        "Channel-Write-Codec-Name",
	"write_rate":         "Channel-Write-Codec-Rate",
	"username":           "Caller-Username",
	"dialplan":           "Caller-Dialplan",
	"caller_id_name":     "Caller-Caller-ID-Name",
	"caller_id_number":   "Caller-Caller-ID-Number",
	"ani":                "Caller-ANI",
	"aniii":              "Caller-Ani-II",
	"network_addr":       "Caller-Network-Addr",
	"destination_number": "Caller-Destination-Number",
	//"uuid": "Caller-Unique-ID", // TODO ??
	"source":  "Caller-Source",
	"context": "Caller-Context",
	"rdnis":   "Caller-Rdnis",
	//"channel_name": "Caller-Channel-Name", // TODO ??
	"profile_index":       "Caller-Profile-Index",
	"created_time":        "Caller-Channel-Created-Time",
	"answered_time":       "Caller-Channel-Answered-Time",
	"hangup_time":         "Caller-Channel-Hangup-Time",
	"transfer_time":       "Caller-Channel-Transfer-Time",
	"screen_bit":          "Caller-Screen-Bit",
	"privacy_hide_name":   "Caller-Privacy-Hide-Name",
	"privacy_hide_number": "Caller-Privacy-Hide-Number",
	"profile_created":     "Caller-Profile-Created-Time",
	// Var
	"sip_h_p-key-flags": "variable_sip_h_P-Key-Flags",
	"sip_h_referred-by": "variable_sip_h_Referred-By",
}
