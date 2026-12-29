package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/webitel/flow_manager/model"

	"github.com/webitel/wlog"

	"golang.org/x/sync/singleflight"
)

var variableGroup singleflight.Group
var variableCache model.ObjectCache

type schemaVariable struct {
	value     string
	encrypted bool
}

func init() {
	variableCache = model.NewLruWithParams(10000, "variable", 10, "")
}

// SchemaVariable returns the value of a global variable. An encrypted one is hidden in the logs of conn.
func (f *FlowManager) SchemaVariable(ctx context.Context, conn model.Connection, name string) string {
	domainId := conn.DomainId()
	key := fmt.Sprintf("%d-%s", domainId, name)

	v, ok := variableCache.Get(key)
	if !ok {
		v, _, _ = variableGroup.Do(key, func() (any, error) {
			return f.loadSchemaVariable(key, domainId, name), nil
		})
	}

	sv, _ := v.(schemaVariable)
	if sv.encrypted {
		model.Hide(conn, name, sv.value)
	}

	return sv.value
}

func (f *FlowManager) SetSchemaVariable(ctx context.Context, domainId int64, vars map[string]*model.SchemaVariable) *model.AppError {
	if len(vars) == 0 {
		return nil
	}
	var err error
	var appErr *model.AppError

	for k, v := range vars {
		if v.Encrypt {
			v.Value, err = f.cert.EncryptBytes(v.Value)
			if err != nil {
				return model.NewAppError("SetSchemaVariable", "app.", nil, err.Error(), 500)
			}
		}
		var buffer bytes.Buffer
		buffer.WriteString(`"`)
		buffer.Write(v.Value)
		buffer.WriteString(`"`)
		v.Value = buffer.Bytes()

		if appErr = f.Store.Schema().SetVariable(domainId, k, v); appErr != nil {
			wlog.Error(appErr.Error())
		}
	}

	return nil
}

func (f *FlowManager) loadSchemaVariable(key string, domainID int64, name string) schemaVariable {
	sb, err := f.Store.Schema().GetVariable(domainID, name)
	if err != nil {
		wlog.Error(
			"getting schema variable from store",
			wlog.Err(err),
			wlog.String("name", name),
			wlog.Int64("domain_id", domainID),
		)

		return schemaVariable{}
	}

	var value string
	if sb.Encrypt {
		raw, err := f.cert.DecryptBytes(sb.Value)
		if err != nil {
			wlog.Error(
				"decrypting schema variable",
				wlog.Err(err),
				wlog.String("name", name),
				wlog.Int64("domain_id", domainID),
			)

			return schemaVariable{}
		}

		value = decodeDecryptedVariableValue(raw)
	} else {
		value = string(sb.Value)
	}

	schVar := schemaVariable{
		value:     value,
		encrypted: sb.Encrypt,
	}

	variableCache.AddWithDefaultExpires(key, schVar)

	return schVar
}

func decodeDecryptedVariableValue(raw []byte) string {
	if l := len(raw); l < 2 || raw[0] != '"' || raw[l-1] != '"' {
		return string(raw)
	}

	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return string(raw)
	}

	return s
}
