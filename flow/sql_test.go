package flow

import (
	"cmp"
	"reflect"
	"strings"
	"testing"
)

func newTestExternalSQLArgs(query, dsn, driver string) ExternalSQLArgs {
	return ExternalSQLArgs{
		Driver:  cmp.Or(driver, "postgres"),
		DSN:     cmp.Or(dsn, "postgres://user:pass@127.0.0.1:5432/test"),
		Query:   cmp.Or(query, "select ${name} from $${table}"),
		Timeout: 1000,
	}
}

func TestExternalSQLArgs_Validate(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		args    ExternalSQLArgs
		wantErr bool
	}{
		{
			name:    "args_with_variables_in_query",
			wantErr: true,
			args:    newTestExternalSQLArgs("", "", ""),
		},
		{
			name:    "only_global_vars_in_query",
			args:    newTestExternalSQLArgs("select * from $${table}", "", ""),
			wantErr: true,
		},
		{
			name:    "only_local_variables_in_query",
			args:    newTestExternalSQLArgs("select * from ${table}", "", ""),
			wantErr: true,
		},
		{
			name: "valid_query",
			args: newTestExternalSQLArgs("select exists (select 1 from space.table where domain = $1)", "", ""),
		},
		{
			name:    "unsupported_driver",
			args:    newTestExternalSQLArgs("select * from table", "", "mariadb"),
			wantErr: true,
		},
		{
			name:    "empty_driver",
			args:    newTestExternalSQLArgs("select * from table", "", " "),
			wantErr: true,
		},
		{
			name:    "empty_dsn",
			args:    newTestExternalSQLArgs("select 1 from table", " ", ""),
			wantErr: true,
		},
		{
			name:    "dsn_with_variables",
			args:    newTestExternalSQLArgs("select 1 from table", "${DSN}", ""),
			wantErr: true,
		},
		{
			name:    "driver_with_variable",
			args:    newTestExternalSQLArgs("select 1 from table", "", "${DRIVER}"),
			wantErr: true,
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.args.Validate()

			if err != nil && !tt.wantErr {
				t.Errorf("got error %v while expecting none", err)
			}

			if err == nil && tt.wantErr {
				t.Error("expected error - got none")
			}
		})
	}
}

func TestTestExternalSQLArgs_Normalize(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		in   ExternalSQLArgs
		want ExternalSQLArgs
	}{
		{
			name: "normalize_driver_and_timeout",
			in:   ExternalSQLArgs{Driver: "pOstgres  ", Timeout: 0},
			want: ExternalSQLArgs{Driver: "postgres", Timeout: defaultExternalSQLTimeout},
		},
		{
			name: "no_need_of_normalizations",
			in:   ExternalSQLArgs{Driver: "mysql", Timeout: 5000},
			want: ExternalSQLArgs{Driver: "mysql", Timeout: 5000},
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tt.in.Normalize()

			if !reflect.DeepEqual(tt.in, tt.want) {
				t.Errorf("not equal wanted result after normalisation")
			}
		})
	}
}

func TestExternalSQLArgs_Prepare(t *testing.T) {
	t.Parallel()

	globalVars := map[string]string{
		"test":    "test",
		"antonio": "banderas",
	}

	lookup := func(name string) string {
		name = compileVarsGlobal.ReplaceAllStringFunc(name, func(s string) string {
			r := compileVarsGlobal.FindStringSubmatch(s)
			if len(r) > 0 {
				return globalVars[r[1]]
			}

			return ""
		})

		return strings.TrimSpace(name)
	}

	testCases := []struct {
		name string
		args ExternalSQLArgs
		want ExternalSQLArgs
	}{
		{
			name: "dsn_and_driver_as_global_vars",
			args: ExternalSQLArgs{Driver: "$${test}", DSN: "$${antonio}"},
			want: ExternalSQLArgs{Driver: "test", DSN: "banderas"},
		},
		{
			name: "dsn_global_driver_local",
			args: ExternalSQLArgs{Driver: "${local}", DSN: "$${antonio}"},
			want: ExternalSQLArgs{Driver: "${local}", DSN: "banderas"},
		},
		{
			name: "dsn_and_driver_local",
			args: ExternalSQLArgs{Driver: "${local}", DSN: "${local_local}"},
			want: ExternalSQLArgs{Driver: "${local}", DSN: "${local_local}"},
		},
		{
			name: "dsn_and_driver_global_not_normalized",
			args: ExternalSQLArgs{Driver: "    $${test}", DSN: "    $${antonio}    "},
			want: ExternalSQLArgs{Driver: "test", DSN: "banderas"},
		},
		{
			name: "empty_dsn_and_non_variable_driver",
			args: ExternalSQLArgs{Driver: "postgres"},
			want: ExternalSQLArgs{Driver: "postgres"},
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tt.args.Prepare(lookup)

			if !reflect.DeepEqual(tt.args, tt.want) {
				t.Errorf("not equal result after preparing")
			}
		})
	}
}
