package call

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/webitel/flow_manager/model"
	"github.com/webitel/wlog"
)

// imMetadataHeader is the custom variables of the call placed from an IM client (Mobile Voice SDK):
// a JSON object, as is or base64 encoded (std or url, padded or not), e.g. {"category":"vip","debt":true}.
const imMetadataHeader = "variable_sip_h_X-Webitel-Metadata"

// limits of the IM call metadata ; over a limit the metadata is not set at all.
const (
	imMetadataMaxSize = 1024 // bytes of the header value
	imMetadataMaxVars = 50
)

// imMetadataKey is the variable name: as the schema variables, no "." (the JSON path of the variable).
var imMetadataKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// setImMetadata sets the custom variables passed by the IM client on the call:
// the schema reads them as ${name}, they are saved in the call history as the variables set by the schema.
func setImMetadata(call model.Call) {
	raw := call.GetVariable(imMetadataHeader)
	if raw == "" {
		return
	}

	vars, err := parseImMetadata(raw)
	if err != nil {
		call.Log().Warn("im call metadata skipped: "+err.Error(), wlog.Int("size", len(raw)))
		return
	}

	if len(vars) == 0 {
		return
	}

	if _, appErr := call.Set(call.Context(), vars); appErr != nil {
		call.Log().Err(appErr)
	}
}

// parseImMetadata decodes the X-Webitel-Metadata value to the call variables:
// strings, numbers and booleans as is, null skipped, objects and arrays as their JSON.
func parseImMetadata(raw string) (model.Variables, error) {
	if len(raw) > imMetadataMaxSize {
		return nil, fmt.Errorf("size %d is over %d bytes", len(raw), imMetadataMaxSize)
	}

	data := []byte(strings.TrimSpace(raw))
	if len(data) > 0 && data[0] != '{' {
		var err error
		if data, err = decodeBase64(string(data)); err != nil {
			return nil, fmt.Errorf("not a JSON object nor base64: %w", err)
		}
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil {
		return nil, fmt.Errorf("not a JSON object: %w", err)
	}

	if len(obj) > imMetadataMaxVars {
		return nil, fmt.Errorf("%d variables is over %d", len(obj), imMetadataMaxVars)
	}

	vars := make(model.Variables, len(obj))
	for k, v := range obj {
		if !imMetadataKey.MatchString(k) {
			return nil, fmt.Errorf("bad variable name %q", k)
		}

		v = bytes.TrimSpace(v)
		switch {
		case bytes.Equal(v, []byte("null")):
			continue
		case len(v) > 0 && v[0] == '"':
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				return nil, fmt.Errorf("variable %q: %w", k, err)
			}
			vars[k] = s
		default:
			// number, bool, object, array
			vars[k] = string(v)
		}
	}

	return vars, nil
}

func decodeBase64(s string) ([]byte, error) {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return bytes.TrimSpace(b), nil
		}
	}

	return nil, fmt.Errorf("bad base64")
}
