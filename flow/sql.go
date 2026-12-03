package flow

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/webitel/flow_manager/model"
)

const (
	Postgres string = "postgres"
	MySQL    string = "mysql"
	SQLite   string = "sqlite"
	SQLite3  string = "sqlite3"
)

var supportedDrivers = map[string]struct{}{
	Postgres: {},
	MySQL:    {},
	SQLite3:  {},
	SQLite:   {},
}

const defaultExternalSQLTimeout int = 1000

type ExternalSQLArgs struct {
	Driver  string `json:"driver"`
	DSN     string `json:"dns"`
	Query   string `json:"query"`
	Params  []any  `json:"params"`
	Timeout int    `json:"timeout"`
}

func DefaultExternalSQLArgs() *ExternalSQLArgs {
	return &ExternalSQLArgs{Timeout: defaultExternalSQLTimeout}
}

func (a *ExternalSQLArgs) QueryTimeout() time.Duration {
	return time.Duration(a.Timeout) * time.Millisecond
}

func (a *ExternalSQLArgs) Normalize() *ExternalSQLArgs {
	if a == nil {
		return a
	}

	a.Driver = strings.TrimSpace(strings.ToLower(a.Driver))

	if a.Timeout <= 0 {
		a.Timeout = defaultExternalSQLTimeout
	}

	return a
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
			"Prepare",
			"flow.sql_args.prepare.variables_usage",
			nil,
			"sql: query contains raw variables pattern",
			http.StatusBadRequest,
		)
	}

	if a.Driver == "" {
		return ErrorRequiredParameter("sql", "driver")
	}

	if _, ok := supportedDrivers[a.Driver]; !ok {
		return model.NewAppError(
			"Validate",
			"flow.sql_args.validate.driver",
			nil,
			fmt.Sprintf("sql: currently unsupported driver %q", a.Driver),
			http.StatusBadRequest,
		)
	}

	if compileVars.MatchString(a.Driver) {
		return model.NewAppError(
			"Validate",
			"flow.sql_args.validate.driver.local_variables",
			nil,
			"sql: local variables usage in driver is unsupported",
			http.StatusBadRequest,
		)
	}

	if strings.TrimSpace(a.DSN) == "" {
		return ErrorRequiredParameter("sql", "dsn")
	}

	if compileVars.MatchString(a.DSN) {
		return model.NewAppError(
			"Validate",
			"flow.sql_args.dsn.local_variables",
			nil,
			"sql: local variables usage in dsn is unsupported",
			http.StatusBadRequest,
		)
	}

	return nil
}

func (a *ExternalSQLArgs) Prepare(fn func(string) string) *ExternalSQLArgs {
	a.DSN = fn(a.DSN)
	a.Driver = fn(a.Driver)

	return a
}

func (r *router) SQLHandler(ctx context.Context, scope *Flow, conn model.Connection, args any) (model.Response, *model.AppError) {
	req := DefaultExternalSQLArgs()
	if err := scope.DecodeSrc(args, req); err != nil {
		return nil, err
	}

	if err := req.Prepare(scope.parseGlobalVariables).Normalize().Validate(); err != nil {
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
