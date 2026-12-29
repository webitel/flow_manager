package flow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	"github.com/webitel/flow_manager/gen/ai_bots"
	"github.com/webitel/flow_manager/gen/workflow"
	"github.com/webitel/flow_manager/model"
)

type GeminiPart struct {
	Text    string `json:"text"`
	Through bool   `json:"through"`
}

type GeminiMessage struct {
	Parts []GeminiPart `json:"parts"`
	Role  string       `json:"role"`
}

type BotTimeout struct {
	Actions model.Applications `json:"_"`
	Sec     int32              `json:"sec"`
}

type BotParams struct {
	Profile struct {
		Id int64 `json:"id"`
	} `json:"profile"`
	Timeout       map[string]BotTimeout `json:"timeout"`
	Functions     []*BotFunction        `json:"functions"`
	TranscribeVar string                `json:"transcribeVar"`
	// TranscribeModel  string                `json:"transcribeModel"`
	// TranscribeClient string                `json:"transcribeClient"`
	Variables    map[string]string `json:"variables"`
	StartMessage string            `json:"startMessage"`
	Model        string            `json:"model"`
}

type GeminiVad struct {
	Enabled                  bool   `json:"enabled"`
	StartOfSpeechSensitivity string `json:"startOfSpeechSensitivity"`
	EndOfSpeechSensitivity   string `json:"endOfSpeechSensitivity"`
	PrefixPaddingMs          int32  `json:"prefixPaddingMs"`
	SilenceDurationMs        int32  `json:"silenceDurationMs"`
	ActivityHandling         string `json:"activityHandling"`
}

type Gemini struct {
	BotParams
	Rate              string        `json:"rate"`
	SystemInstruction GeminiMessage `json:"systemInstruction"`
	Prompt            string        `json:"prompt"`
	VoiceName         string        `json:"voiceName"`
	MediaResolution   string        `json:"mediaResolution"`
	Temperature       float32       `json:"temperature"`
	Language          string        `json:"language"`
	Vad               *GeminiVad    `json:"vad"`
	// Hints for the caller-side transcript only; see ai_bots protos/bots.proto.
	TranscriptionLanguages  []string `json:"transcriptionLanguages"`
	TranscriptionVocabulary []string `json:"transcriptionVocabulary"`
	// Live API tuning; see ai_bots protos/bots.proto. Empty = not sent.
	// ThinkingLevel: MINIMAL, LOW, MEDIUM, HIGH, XHIGH (gemini-4-live; 3.8 rejects it).
	// TextNormalization: AUTO, ENABLED, DISABLED.
	ThinkingLevel     string            `json:"thinkingLevel"`
	TextNormalization string            `json:"textNormalization"`
	Labels            map[string]string `json:"labels"`
	// ExtraJson is laid over the Live connect config by ai_bots
	// (genai.LiveConnectConfig field names). Accepts a JSON object or a
	// string holding one.
	ExtraJson         any `json:"extraJson"`
	SessionResumption *struct {
		Handle      string `json:"handle"`
		Transparent bool   `json:"transparent"`
	} `json:"sessionResumption"`
}

type BotFunction struct {
	Actions     model.Applications `json:"_"`
	Behavior    string             `json:"behavior"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Idempotent  bool               `json:"idempotent"`
	TimeoutMs   int32              `json:"timeoutMs"`
	Parameters  any                `json:"parameters"`
}

func (r *router) withApplications(apps ApplicationHandlers) Router {
	r2 := *r
	r2.apps = maps.Clone(r.apps)

	for k, v := range apps {
		r2.apps[k] = v
	}

	return &r2
}

type BotResult struct {
	Exit         bool           `json:"exit"`
	WillContinue bool           `json:"willContinue"`
	Response     map[string]any `json:"response"`
	Scheduling   string         `json:"scheduling"`
	Content      string         `json:"content"`
	// ParseVariables substitutes ${var} in Content after it is decoded.
	// Content from the embed app arrives base64-encoded, so the schema-level
	// substitution never sees the ${...} written inside knowledge-base text.
	// Opt-in: an unknown ${...} becomes an empty string.
	ParseVariables bool `json:"parseVariables"`
	Tts            *struct {
		Model    string `json:"model"`
		Text     string `json:"text"`
		StopTalk bool   `json:"stopTalk"`
	} `json:"tts"`
}

type Embed struct {
	Profile struct {
		Id int64 `json:"id"`
	} `json:"profile"`
	Query     string  `json:"query"`
	Threshold float32 `json:"threshold"`
	Limit     int32   `json:"limit"`
	Set       string
}

func (r *router) embed(ctx context.Context, scope *Flow, conn model.Connection, args any) (model.Response, *model.AppError) {
	var argv Embed
	if err := scope.Decode(args, &argv); err != nil {
		return model.CallResponseError, err
	}

	embed, err := r.fm.AiBots.Embed().GetContent(ctx, &ai_bots.GetContentRequest{
		DomainId:  conn.DomainId(),
		ProfileId: argv.Profile.Id,
		Query:     argv.Query,
		Threshold: argv.Threshold,
		Limit:     argv.Limit,
	})
	if err != nil {
		return model.CallResponseError, model.NewAppError("embed", "bot.embed.get_content", nil, err.Error(), http.StatusInternalServerError)
	}

	// The content from the embedding service is likely raw text, not base64.
	// Encoding it here might be unexpected for the user.
	// If the content is indeed binary, this is correct. Otherwise, this line might be removed.
	encodedContent := base64.StdEncoding.EncodeToString([]byte(embed.Content))

	return conn.Set(ctx, model.Variables{
		argv.Set: encodedContent,
	})
}

// botResultContent decodes base64 content (the embed app stores it that way)
// and, when parse is set, substitutes the flow variables in the result.
func botResultContent(raw string, parse func(string) string) string {
	content := raw
	if b, err := base64.StdEncoding.DecodeString(raw); err == nil {
		content = string(b)
	}
	if parse != nil {
		content = parse(content)
	}
	return content
}

func (r *router) botReturnResult(ctx context.Context, scope *Flow, conn model.Connection, args any) (model.Response, *model.AppError) {
	var argv BotResult

	argsArr, ok := args.([]any)
	if !ok || len(argsArr) < 2 {
		return model.CallResponseError, model.NewAppError("botReturnResult", "bot.return.args", nil, "invalid arguments", http.StatusBadRequest)
	}

	if err := scope.Decode(argsArr[0], &argv); err != nil {
		return model.CallResponseError, err
	}

	var parse func(string) string
	if argv.ParseVariables {
		parse = func(text string) string { return conn.ParseText(text) }
	}
	content := botResultContent(argv.Content, parse)

	scope.SetCancel()
	chanResult, ok := argsArr[1].(chan workflow.BotExecuteResponse)
	if !ok {
		return model.CallResponseError, model.NewAppError("botReturnResult", "bot.return.channel", nil, "result channel is of wrong type", http.StatusInternalServerError)
	}

	result := workflow.BotExecuteResponse{
		WillContinue: argv.WillContinue,
		Scheduling:   argv.Scheduling,
		Exit:         argv.Exit,
	}
	if argv.Response == nil {
		argv.Response = make(map[string]any)
	}

	if content != "" {
		argv.Response["output"] = content
	}

	var err error
	result.Response, err = structpb.NewStruct(argv.Response)
	if err != nil {
		return model.CallResponseError, model.NewAppError("botReturnResult", "bot.return.struct", nil, err.Error(), http.StatusInternalServerError)
	}

	if argv.Tts != nil {
		result.Tts = &workflow.BotExecuteResponse_TTS{
			Model:    argv.Tts.Model,
			Text:     argv.Tts.Text,
			StopTalk: argv.Tts.StopTalk,
		}
	}

	// chanResult has room for exactly one result and is never closed, so a
	// non-blocking send cannot panic or park a goroutine. A second
	// returnResult in the same function call is dropped.
	select {
	case chanResult <- result:
	default:
		conn.Log().Warn("bot function result already returned, dropping another one")
	}

	return model.CallResponseOK, nil
}

// executeAndGetResponse is a helper to run a sub-flow (fork) for a function or timeout
// and wait for its result via the 'returnResult' application.
func (r *router) executeAndGetResponse(ctx context.Context, scope *Flow, conn model.Connection, forkName string, actions model.Applications) (*workflow.BotExecuteResponse, error) {
	// Never closed: botReturnResult may still run after this returns (ctx
	// cancelled mid-fork), and a send on a closed channel killed the process
	// ("panic: send on closed channel", botReturnResult). The buffer holds the
	// one result we wait for; it is garbage-collected with the call.
	funcResp := make(chan workflow.BotExecuteResponse, 1)

	// A handler of its own for this call, not written back to scope.handler:
	// the model can call several functions at once (or a function and a
	// timeout event), and with a shared handler one call's returnResult wrote
	// into another call's channel.
	handler := scope.handler.AddApplications(map[string]*Application{
		"returnResult": {
			AllowNoConnect: false,
			Handler:        r.doExecute(r.botReturnResult),
			ArgsParser: func(resultChan chan workflow.BotExecuteResponse) ApplicationArgsParser {
				return func(c model.Connection, args ...any) any {
					// The arguments from the flow are in args[0]. We append our result channel.
					return append(args, resultChan)
				}
			}(funcResp),
		},
		"embed": {
			AllowNoConnect: false,
			Handler:        r.doExecute(r.embed),
		},
	})
	// This router is specific to the callback execution context.

	forkedScope := scope.Fork(forkName, actions)
	forkedScope.handler = handler
	Route(ctx, forkedScope, handler)

	// Wait for the result.
	select {
	case response := <-funcResp:
		return &response, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func botOnlyText(conn model.Connection) (bool, *model.AppError) {
	switch conn.Type() {
	case model.ConnectionTypeCall:
		return false, nil
	case model.ConnectionTypeChat:
		return true, nil
	default:
		return false, model.NewRequestError("gemini.bots", fmt.Sprintf("unsupported connection type %d", conn.Type()))
	}
}

type Pipeline struct {
	BotParams
	Tts struct {
		Id    int64   `json:"id"`
		Extra any     `json:"extra,omitempty"`
		Voice string  `json:"voice,omitempty"`
		Speed float32 `json:"speed,omitempty"`
	} `json:"tts"`
	Stt struct {
		Id          int64  `json:"id"`
		Language    string `json:"language"`
		Punctuation bool   `json:"punctuation"`
		Extra       any    `json:"extra,omitempty"`
	}
	Llm struct {
		Id    int64  `json:"id"`
		Extra any    `json:"extra,omitempty"`
		Model string `json:"model"`
	} `json:"llm"`
	System       string `json:"system,omitempty"`
	StartMessage string `json:"startMessage,omitempty"`
}

func (r *router) cascadeVoice(ctx context.Context, scope *Flow, conn model.Connection, args any) (model.Response, *model.AppError) {
	var argv Pipeline
	var aerr *model.AppError
	if aerr = scope.Decode(args, &argv); aerr != nil {
		return nil, aerr
	}
	if aerr = scope.Decode(args, &argv.BotParams); aerr != nil {
		return nil, aerr
	}

	tools := make([]*ai_bots.PipelineTool, 0, len(argv.BotParams.Functions))

	for _, tool := range argv.BotParams.Functions {
		j, _ := json.Marshal(tool.Parameters)

		tools = append(tools, &ai_bots.PipelineTool{
			Name:        tool.Name,
			Description: tool.Description,
			SchemaJson:  string(j),
			Idempotent:  tool.Idempotent,
			TimeoutMs:   int32(1000 * 1000 * 5), // todo
		})
	}

	var extraTssJson, extraSttJson, extraLmmJson []byte

	if argv.Tts.Extra != nil {
		extraTssJson, _ = json.Marshal(argv.Tts.Extra)
	}
	if argv.Stt.Extra != nil {
		extraSttJson, _ = json.Marshal(argv.Stt.Extra)
	}

	if argv.Llm.Extra != nil {
		extraLmmJson, _ = json.Marshal(argv.Llm.Extra)
	}

	result, err := r.fm.AiBots.Bot().Pipeline(ctx, &ai_bots.PipelineRequest{
		Input: &ai_bots.PipelineRequest_Initial_{
			Initial: &ai_bots.PipelineRequest_Initial{
				DomainId:       conn.DomainId(),
				CallId:         conn.Id(),
				FlowConnection: r.fm.ConnectionString(),
				SttProfileId:   argv.Stt.Id,
				LlmProfileId:   argv.Llm.Id,
				TtsProfileId:   argv.Tts.Id,
				StartMessage:   argv.StartMessage,
				Stt: &ai_bots.PipelineSTTParams{
					Language:    argv.Stt.Language,
					Punctuation: argv.Stt.Punctuation,
					ExtraJson:   string(extraSttJson),
				},
				Llm: &ai_bots.PipelineLLMParams{
					Model:     argv.Llm.Model,
					ExtraJson: string(extraLmmJson),
				},
				Tts: &ai_bots.PipelineTTSParams{
					Voice: argv.Tts.Voice,
					// SampleRate: 0,
					Speed:     argv.Tts.Speed,
					ExtraJson: string(extraTssJson),
				},
				Tools:  tools,
				System: argv.System,
			},
		},
	},
	)
	if err != nil {
		return nil, model.NewInternalError("pipeline.connect", err.Error())
	}

	dialog := result.GetConnected()

	m := args.(map[string]any)
	if aerr = argv.setupFunctions(m); aerr != nil {
		return nil, aerr
	}

	return r.bot(ctx, scope, conn, dialog.GetConnection(), dialog.GetDialogId(), argv.BotParams, int(dialog.GetInputRate()))
}

func (r *router) gemini(ctx context.Context, scope *Flow, conn model.Connection, args any) (model.Response, *model.AppError) {
	var argv Gemini
	var textBot bool
	var err *model.AppError
	if err = scope.Decode(args, &argv); err != nil {
		return nil, err
	}
	if err = scope.Decode(args, &argv.BotParams); err != nil {
		return nil, err
	}

	textBot, err = botOnlyText(conn)
	if err != nil {
		return model.CallResponseError, err
	}

	channel := "call"
	if textBot {
		channel = "chat"
	}

	jsonFunctions, _ := json.Marshal(argv.Functions)

	initial := &ai_bots.GeminiRequest_Initial{
		TextBot:          textBot,
		Channel:          channel,
		DomainId:         conn.DomainId(),
		FlowConnection:   r.fm.ConnectionString(),
		ProfileId:        argv.Profile.Id,
		CallId:           conn.Id(),
		Functions:        jsonFunctions,
		TranscribeClient: "todo", // argv.TranscribeClient,
		TranscribeModel:  "todo", // argv.TranscribeModel,
		TranscribeVar:    argv.TranscribeVar,

		SystemInstruction: &ai_bots.GeminiRequest_SystemInstruction{
			Role:  argv.SystemInstruction.Role,
			Parts: make([]*ai_bots.GeminiRequest_SystemInstruction_Part, 0, len(argv.SystemInstruction.Parts)),
		},
		VoiceName:       argv.VoiceName,
		Language:        argv.Language,
		Temperature:     argv.Temperature,
		MediaResolution: argv.MediaResolution,
		Model:           argv.Model,
		StartMessage:    argv.StartMessage,

		TranscriptionLanguages:  argv.TranscriptionLanguages,
		TranscriptionVocabulary: argv.TranscriptionVocabulary,

		ThinkingLevel:     argv.ThinkingLevel,
		TextNormalization: argv.TextNormalization,
		Labels:            argv.Labels,
	}

	if initial.ExtraJson, err = geminiExtraJson(argv.ExtraJson); err != nil {
		return model.CallResponseError, err
	}

	if argv.SessionResumption != nil {
		initial.SessionResumption = &ai_bots.GeminiRequest_Initial_SessionResumption{
			Handle:      argv.SessionResumption.Handle,
			Transparent: argv.SessionResumption.Transparent,
		}
	}

	for _, v := range argv.SystemInstruction.Parts {
		initial.SystemInstruction.Parts = append(initial.SystemInstruction.Parts, &ai_bots.GeminiRequest_SystemInstruction_Part{
			Thought: v.Through,
			Text:    v.Text,
		})
	}

	if argv.Vad != nil && argv.Vad.Enabled {
		initial.Vad = &ai_bots.GeminiRequest_VAD{
			StartOfSpeechSensitivity: argv.Vad.StartOfSpeechSensitivity,
			EndOfSpeechSensitivity:   argv.Vad.EndOfSpeechSensitivity,
			PrefixPaddingMs:          argv.Vad.PrefixPaddingMs,
			SilenceDurationMs:        argv.Vad.SilenceDurationMs,
			ActivityHandling:         argv.Vad.ActivityHandling,
		}
	}

	m := args.(map[string]any)
	if err = argv.setupFunctions(m); err != nil {
		return nil, err
	}

	if t, ok := m["timeout"].(map[string]any); argv.Timeout != nil && ok {
		for k, v := range t {
			obj := v.(map[string]any)
			if tf, ok := argv.Timeout[k]; ok {
				tf.Actions, err = parseOutputs("actions", obj)
				argv.Timeout[k] = tf
				initial.Events = append(initial.Events, &ai_bots.GeminiRequest_Initial_TimeoutEvent{
					Name: k,
					Sec:  tf.Sec,
				})
			}
		}
	}

	res, e := r.fm.AiBots.Bot().Gemini(ctx, &ai_bots.GeminiRequest{
		Input: &ai_bots.GeminiRequest_Initial_{
			Initial: initial,
		},
	})
	if e != nil {
		return nil, model.NewInternalError("gemini.connect", e.Error())
	}

	var connection, dialogId string
	var rate int64
	switch out := res.Output.(type) {
	case *ai_bots.GeminiResponse_Connected:
		connection = out.Connected.Connection
		dialogId = out.Connected.DialogId
		rate = out.Connected.InputRate
	default:
		return nil, model.NewAppError("gemini", "gemini.gemini", nil, "failed to get connected response", http.StatusInternalServerError)
	}

	if rate == 0 {
		rate = 16000
	}

	return r.bot(ctx, scope, conn, connection, dialogId, argv.BotParams, int(rate))
}

type OpenAi struct {
	BotParams
	Instructions []struct {
		Text string `json:"text"`
	} `json:"instructions"`
	Voice                   string                                                 `json:"voice"`
	Language                string                                                 `json:"language"`
	InputAudioTranscription *ai_bots.OpenAIRequest_Initial_InputAudioTranscription `json:"inputAudioTranscription"`
	TurnDetection           *struct {
		Threshold         float32 `json:"threshold"`
		PrefixPaddingMs   int32   `json:"prefixPaddingMs"`
		SilenceDurationMs int32   `json:"silenceDurationMs"`
	} `json:"turnDetection"`
	ToolChoice               string  `json:"toolChoice"`
	Temperature              float32 `json:"temperature"`
	MaxResponseOutputTokens  int32   `json:"maxResponseOutputTokens"`
	InputAudioNoiseReduction string  `json:"inputAudioNoiseReduction"`
}

func (r *router) openai(ctx context.Context, scope *Flow, conn model.Connection, args any) (model.Response, *model.AppError) {
	var argv OpenAi
	var textBot bool
	var err *model.AppError
	if err = scope.Decode(args, &argv); err != nil {
		return nil, err
	}
	if err = scope.Decode(args, &argv.BotParams); err != nil {
		return nil, err
	}

	textBot, err = botOnlyText(conn)
	if err != nil {
		return model.CallResponseError, err
	}

	channel := "call"
	if textBot {
		channel = "chat"
	}

	jsonFunctions, _ := json.Marshal(argv.Functions)
	instructions := ""

	var l int
	for i, v := range argv.Instructions {
		if v.Text == "" {
			continue
		}
		if i > 0 && l > 0 && instructions[l-1] != '.' {
			instructions += ". "
		}
		instructions += v.Text
		l += len(instructions)
	}

	initial := &ai_bots.OpenAIRequest_Initial{
		FlowConnection: r.fm.ConnectionString(),
		DomainId:       conn.DomainId(),
		ProfileId:      argv.Profile.Id,
		TextBot:        textBot,
		Channel:        channel,
		CallId:         conn.Id(),
		// TranscribeClient: argv.TranscribeClient,
		// TranscribeModel:  argv.TranscribeModel,
		TranscribeVar: argv.TranscribeVar,
		Functions:     jsonFunctions,
		StartMessage:  argv.StartMessage,
		Model:         argv.Model,

		Instructions:             instructions,
		Language:                 argv.Language,
		Voice:                    argv.Voice,
		InputAudioTranscription:  argv.InputAudioTranscription,
		TurnDetection:            nil,
		ToolChoice:               argv.ToolChoice,
		Temperature:              argv.Temperature,
		MaxResponseOutputTokens:  argv.MaxResponseOutputTokens,
		InputAudioNoiseReduction: argv.InputAudioNoiseReduction,
	}

	if argv.TurnDetection != nil {
		initial.TurnDetection = &ai_bots.OpenAIRequest_Initial_TurnDetection{
			Threshold:         argv.TurnDetection.Threshold,
			PrefixPaddingMs:   argv.TurnDetection.PrefixPaddingMs,
			SilenceDurationMs: argv.TurnDetection.SilenceDurationMs,
		}
	}

	m := args.(map[string]any)
	if err = argv.setupFunctions(m); err != nil {
		return nil, err
	}
	if t, ok := m["timeout"].(map[string]any); argv.Timeout != nil && ok {
		for k, v := range t {
			obj := v.(map[string]any)
			if tf, ok := argv.Timeout[k]; ok {
				tf.Actions, err = parseOutputs("actions", obj)
				argv.Timeout[k] = tf
				initial.Events = append(initial.Events, &ai_bots.OpenAIRequest_Initial_TimeoutEvent{
					Name: k,
					Sec:  tf.Sec,
				})
			}
		}
	}

	res, e := r.fm.AiBots.Bot().OpenAI(ctx, &ai_bots.OpenAIRequest{
		Input: &ai_bots.OpenAIRequest_Initial_{
			Initial: initial,
		},
	})
	if e != nil {
		return nil, model.NewInternalError("bot.openai.connect", e.Error())
	}
	var rate int
	var connection, dialogId string
	switch out := res.Output.(type) {
	case *ai_bots.OpenAIResponse_Connected:
		connection = out.Connected.Connection
		dialogId = out.Connected.DialogId
		rate = int(out.Connected.InputRate)
	default:
		return nil, model.NewAppError("openai", "bot.openai", nil, "failed to get connected response", http.StatusInternalServerError)
	}

	if rate == 0 {
		rate = 24000
	}

	return r.bot(ctx, scope, conn, connection, dialogId, argv.BotParams, rate)
}

func (r *router) bot(ctx context.Context, scope *Flow, conn model.Connection, connection, dialogId string, argv BotParams, inputRate int) (model.Response, *model.AppError) {
	if len(argv.Functions) > 0 || len(argv.Timeout) > 0 {
		cb := func(ctx context.Context, v any) (any, error) {
			req, ok := v.(*workflow.BotExecuteRequest)
			if !ok {
				return nil, errors.New("unknown request type for callback")
			}

			switch data := req.Data.(type) {
			case *workflow.BotExecuteRequest_Timeout_:
				timeout, ok := argv.Timeout[data.Timeout.Event]
				if !ok {
					return nil, model.NewAppError("bot", "bot.timeout", nil, "timeout event not found", http.StatusInternalServerError)
				}
				return r.executeAndGetResponse(ctx, scope, conn, "function-timeout", timeout.Actions)

			case *workflow.BotExecuteRequest_Function_:
				exec := data.Function
				fn, err := argv.getFunctionByName(exec.Name)
				if err != nil {
					conn.Log().Error(err.Error())
					return nil, err
				}

				if exec.Args != nil {
					conn.Set(ctx, exec.Args.AsMap())
				}
				return r.executeAndGetResponse(ctx, scope, conn, fmt.Sprintf("function-%s", fn.Name), fn.Actions)
			default:
				return nil, errors.New("unknown data type in VoiceBotExecuteRequest")
			}
		}
		r.fm.Callback().Register(dialogId, cb)
		defer r.fm.Callback().Unregister(dialogId)
	}

	switch conn.Type() {
	case model.ConnectionTypeCall:
		return conn.(model.Call).Bot(ctx, connection, inputRate, dialogId, argv.Variables)
	case model.ConnectionTypeChat:
		// ctx2 := r.fm.AiBots.WithConnection(ctx, connection)
		return conn.(model.Conversation).Bot(ctx, r.fm.AiBots.Converse(), dialogId)
	default:
		return model.CallResponseError, nil
	}
}

func parseOutputs(propertyName string, props map[string]any) (model.Applications, *model.AppError) {
	if apps, ok := props[propertyName].([]any); ok {
		return ArrInterfaceToArrayApplication(apps), nil
	}
	return nil, model.NewAppError("Voice.Parse", "voice.valid.props", nil, fmt.Sprintf("bad arguments %v", props), http.StatusBadRequest)
}

func (bp *BotParams) setupFunctions(m map[string]any) (err *model.AppError) {
	// m := args.(map[string]any)
	if f, ok := m["functions"].([]any); bp.Functions != nil && ok {
		for i, fn := range f {
			fnObj := fn.(map[string]any)
			name, _ := fnObj["name"].(string)
			if bp.Functions[i].Name != name {
				return ErrorRequiredParameter("bot", "function name")
			}
			bp.Functions[i].Actions, err = parseOutputs("actions", fnObj)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *BotParams) getFunctionByName(name string) (*BotFunction, error) {
	for _, f := range g.Functions {
		if f.Name == name {
			return f, nil
		}
	}
	return nil, fmt.Errorf("function %s not found", name)
}

// geminiExtraJson turns the schema's extraJson (an object, or a string that
// holds one) into the raw JSON ai_bots expects. ai_bots validates the keys.
func geminiExtraJson(v any) (string, *model.AppError) {
	switch t := v.(type) {
	case nil:
		return "", nil
	case string:
		t = strings.TrimSpace(t)
		if t == "" {
			return "", nil
		}
		if !json.Valid([]byte(t)) {
			return "", model.NewRequestError("gemini.extra_json", "extraJson is not valid JSON")
		}
		return t, nil
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return "", model.NewRequestError("gemini.extra_json", err.Error())
		}
		return string(b), nil
	}
}
