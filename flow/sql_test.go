package flow

import (
	"cmp"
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
			name:    "empty_dsn",
			args:    newTestExternalSQLArgs("select 1 from table", " ", ""),
			wantErr: true,
		},
		{
			name:    "dsn_with_variables",
			args:    newTestExternalSQLArgs("select 1 from table", "${DSN}", ""),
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
