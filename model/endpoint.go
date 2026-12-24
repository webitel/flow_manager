package model

import "github.com/lib/pq"

// Endpoint is a destination of a bridge. Variables is a list of name=value, not escaped.
type Endpoint struct {
	Id          *int              `json:"id" db:"id"`
	Name        *string           `json:"name" db:"name"`
	Idx         int               `json:"idx" db:"idx"`
	TypeName    string            `json:"type_name" db:"type_name"`
	Dnd         *bool             `json:"dnd" db:"dnd"`
	Destination *string           `json:"destination" db:"destination"`
	Number      *string           `json:"number" db:"-"`
	Variables   pq.StringArray    `json:"variables" db:"variables"`
	Params      map[string]string `json:"parameters"`
	HasPush     *bool             `json:"has_push" db:"has_push"`
	// HangupCause - do not originate, fail this endpoint with the cause (im)
	HangupCause string `json:"hangup_cause,omitempty" db:"-"`
}
