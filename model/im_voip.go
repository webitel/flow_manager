package model

import "context"

// ImVoipContact is the SIP route of the IM contact resolved by im-account-service (voip.Identity).
type ImVoipContact struct {
	Id        string // SIP user
	Name      string
	Realm     string
	Variables map[string]string
	// BotFlowId is the voice flow schema of the IM bot to handle calls to it ; 0 - not a bot.
	BotFlowId int64
	// HangupCause is set when the call to this contact must not be originated.
	HangupCause string
	// Decline is the reason of the HangupCause (voip.DeclineCode: status message) to log.
	Decline string
}

func (c *ImVoipContact) Destination() string {
	return c.Id + "@" + c.Realm
}

// ImVoipPeer is the trusted (authenticated) caller identity the voip contact is resolved from ;
// see voip.ContactRequest.from. Set exactly one field.
type ImVoipPeer struct {
	// Id is the IM contact of the [bot] or [webitel] user caller.
	Id string
	// SessionId is the SIP authenticated device session (OpenSIPS auth_id) of the IM end-User caller.
	SessionId string
	// UserId is the IM end-User caller (im-contact.id) VIA the App (UserApp).
	UserId string
	// UserApp is the App (client_id) the UserId is signed-in VIA.
	UserApp string
}

type ImVoipResolver interface {
	// GetVoipContact resolves the contact id with the call policy from the caller ;
	// from nil - lookup only: the contact is declined (HangupCause is set).
	GetVoipContact(ctx context.Context, domainId int64, id string, from *ImVoipPeer) (*ImVoipContact, *AppError)
}

// SipCodeToHangupCause maps the SIP decline status of the voip contact to the FreeSWITCH hangup cause.
func SipCodeToHangupCause(code int32) string {
	switch code {
	case 404:
		return "UNALLOCATED_NUMBER"
	case 480:
		return "NO_USER_RESPONSE"
	case 486:
		return "USER_BUSY"
	case 603:
		return "CALL_REJECTED"
	default:
		return "CALL_REJECTED"
	}
}
