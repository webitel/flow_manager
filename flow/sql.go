package flow

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/webitel/flow_manager/model"
)

const defaultExternalSQLTimeout int = 1000

type ExternalSQLArgs struct {
	Driver  string `json:"driver"`
	DSN     string `json:"dns"`
	Query   string `json:"query"`
	Params  []any  `json:"params"`
	Timeout int    `json:"timeout"`
}

func (a *ExternalSQLArgs) QueryTimeout() time.Duration {
	tm := a.Timeout
	if tm <= 0 {
		tm = defaultExternalSQLTimeout
	}

	return time.Duration(tm) * time.Millisecond
}

func (a *ExternalSQLArgs) Validate() *model.AppError {
	if a == nil {
		return ErrorRequiredParameter("sql", "args")
	}

	if strings.TrimSpace(a.Query) == "" {
		return ErrorRequiredParameter("sql", "query")
	}

	// find global variables + local
	if compileVars.MatchString(a.Query) {
		return model.NewAppError(
			"Flow.SQL",
			"flow.app.sql.valid.query_variables",
			nil,
			"sql: variables are not allowed in query, pass them via params with placeholders",
			http.StatusBadRequest,
		)
	}

	if a.Driver == "" {
		return ErrorRequiredParameter("sql", "driver")
	}

	if strings.TrimSpace(a.DSN) == "" {
		return ErrorRequiredParameter("sql", "dsn")
	}

	if compileVars.MatchString(a.DSN) {
		return model.NewAppError(
			"Flow.SQL",
			"flow.app.sql.valid.dsn_variables",
			nil,
			"sql: local variables usage in dsn is unsupported",
			http.StatusBadRequest,
		)
	}

	return nil
}

func (r *router) SQLHandler(ctx context.Context, scope *Flow, conn model.Connection, args any) (model.Response, *model.AppError) {
	req := ExternalSQLArgs{}
	if err := scope.DecodeSrc(args, &req); err != nil {
		return nil, err
	}

	req.DSN = scope.parseGlobalVariables(req.DSN)
	req.Driver = scope.parseGlobalVariables(req.Driver)

	if err := req.Validate(); err != nil {
		return nil, err
	}

	if err := scope.Decode(req.Params, &req.Params); err != nil {
		return nil, err
	}

	db, err := r.fm.GetSqlDb(ctx, req.Driver, req.DSN)
	if err != nil {
		return model.CallResponseError, err
	}

	cancelCtx, cancel := context.WithTimeout(ctx, req.QueryTimeout())
	defer cancel()

	result, err := db.Query(cancelCtx, req.Query, req.Params)
	if err != nil {
		return model.CallResponseError, err
	}

	return conn.Set(ctx, result)
}
