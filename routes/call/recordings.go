package call

import (
	"cmp"
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/webitel/flow_manager/flow"
	"github.com/webitel/flow_manager/model"
)

type RecordFileArg struct {
	Name          string
	Type          string
	MaxSec        int    `json:"maxSec"`
	SilenceThresh int    `json:"silenceThresh"`
	SilenceHits   int    `json:"silenceHits"`
	Terminators   string `json:"terminators"`
	VoiceMail     bool   `json:"voiceMail"`
}

const (
	recordActionStop           string = "stop"
	defaultRecordSessionFormat string = "mp3"
	defaultRecordSessionMinSec int    = 2
	recordSessionTemplate      string = "${caller_id_number.uri()}_${destination_number.uri()}"
	recordFilePrefix           string = "recordFile_"
	defaultRecordingVarName    string = "wbt_record_session_path"
	defaultSysRecordingVarName string = "wbt_record_all_calls_path"
	sysRecordSessionSuffix     string = "_auto"
)

func recordEpoch() string { return strconv.FormatInt(time.Now().Unix(), 10) }

func formatRecordSessionName(call model.Call) string {
	return recordEpoch() + "_" + model.ParseText(call, recordSessionTemplate)
}

func formatSysRecordingName(call model.Call) string {
	return formatRecordSessionName(call) + sysRecordSessionSuffix
}

type RecordSessionArg struct {
	Action         string
	Name           string
	Type           string
	Stereo         bool
	Bridged        bool
	MinSec         int    `json:"minSec"`
	FollowTransfer bool   `json:"followTransfer"`
	Force          bool   `json:"force"`
	SetVar         string `json:"setVar"`
}

func (a *RecordSessionArg) Normalize(call model.Call) {
	a.Type = strings.ToLower(strings.TrimSpace(a.Type))
	if a.Type == "" {
		a.Type = defaultRecordSessionFormat
	}

	if strings.TrimSpace(a.Name) == "" {
		a.Name = formatRecordSessionName(call)
	}

	normalizeRecordName(&a.Name)
}

func (a *RecordSessionArg) IsStop() bool { return strings.TrimSpace(a.Action) == recordActionStop }

// PathVar returns the set path variable name if specified, or defaultRecordingVarName as a fallback.
func (a *RecordSessionArg) PathVar() string {
	return cmp.Or(strings.TrimSpace(a.SetVar), defaultRecordingVarName)
}

func (a *RecordSessionArg) ToRequest(get func(string) (string, bool)) *model.RecordSessionArgs {
	req := &model.RecordSessionArgs{
		Name:           a.Name,
		Format:         a.Type,
		MinSec:         a.MinSec,
		Stereo:         a.Stereo,
		Bridged:        a.Bridged,
		FollowTransfer: a.FollowTransfer,
		Force:          a.Force,
		PathVar:        a.PathVar(),
	}

	if a.Type == defaultRecordSessionFormat {
		return req
	}

	req.StartedVar = model.RecordSessionStartedVar(req.PathVar)
	if _, started := get(req.StartedVar); !started {
		req.Force = true
	}

	return req
}

func (r *Router) recordFile(ctx context.Context, scope *flow.Flow, call model.Call, args any) (model.Response, *model.AppError) {
	argv := RecordFileArg{
		Name:          recordFilePrefix + recordEpoch(),
		Type:          "mp3",
		MaxSec:        60,
		SilenceThresh: 200,
		SilenceHits:   5,
		Terminators:   "",
	}

	if err := r.Decode(scope, args, &argv); err != nil {
		return nil, err
	}

	if argv.Terminators != "" {
		if _, err := call.Set(ctx, map[string]any{
			"playback_terminators": argv.Terminators,
		}); err != nil {
			return nil, err
		}
	}

	if argv.VoiceMail {
		call.Push(ctx, "wbt_tags", "vm")
	}

	normalizeRecordName(&argv.Name)

	return call.RecordFile(ctx, argv.Name, argv.Type, argv.MaxSec, argv.SilenceThresh, argv.SilenceHits)
}

func (r *Router) recordSession(ctx context.Context, scope *flow.Flow, call model.Call, args any) (model.Response, *model.AppError) {
	argv := RecordSessionArg{MinSec: defaultRecordSessionMinSec}

	if err := r.Decode(scope, args, &argv); err != nil {
		return nil, err
	}

	argv.Normalize(call)

	if argv.IsStop() {
		return call.RecordSessionStop(ctx, argv.PathVar())
	}

	return call.RecordSession(ctx, argv.ToRequest(call.Get))
}

func (r *Router) startRecordAllCalls(ctx context.Context, call model.Call) *model.AppError {
	sysRecordRequest := &model.RecordSessionArgs{
		Name:           formatSysRecordingName(call),
		Format:         defaultRecordSessionFormat,
		MinSec:         defaultRecordSessionMinSec,
		Stereo:         true,
		Bridged:        call.IVRQueueId() == nil,
		FollowTransfer: true,
		Force:          false,
		PathVar:        defaultSysRecordingVarName,
	}

	_, err := call.RecordSession(ctx, sysRecordRequest)

	return err
}

func normalizeRecordName(s *string) {
	if s == nil {
		return
	}

	if !strings.Contains(*s, " ") {
		return
	}

	*s = strings.ReplaceAll(*s, " ", "_")
}
