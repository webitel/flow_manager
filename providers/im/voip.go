package im

import (
	"context"

	v "github.com/webitel/flow_manager/gen/im/service/voip/v1"

	"github.com/webitel/flow_manager/model"
)

// GetVoipContact resolves the IM contact to call over SIP.
// Returns nil when the contact is not found.
func (s *server) GetVoipContact(ctx context.Context, domainId int64, id string, from *model.ImVoipPeer) (*model.ImVoipContact, *model.AppError) {
	c, err := s.client.GetVoipContact(ctx, domainId, id, from)
	if err != nil {
		return nil, model.NewAppError("IM", "im.server.get_voip_contact.api", nil, err.Error(), model.ExtractHTPPStatusCodeFromGRPC(err))
	}

	if c == nil {
		return nil, nil
	}

	res := &model.ImVoipContact{
		Id:        c.GetId(),
		Name:      c.GetName(),
		Realm:     c.GetRealm(),
		Variables: c.GetVar(),
		BotFlowId: c.GetBot().GetVoipFlowId(),
	}

	// TODO: temporary - the caller [from] policy is not enforced until OpenSIPS sends the device session
	// and flow (bridge) gets its trusted caller ; the [to] declines are still applied.
	if d := c.GetDecline(); d == v.DeclineCode_DECLINE_FROM_UNAUTHENTICATED || d == v.DeclineCode_DECLINE_FROM_NOT_PERMITTED {
		s.log.Warn("im voip contact " + id + ": ignored caller decline " + d.String() + ": " + c.GetStatus().GetMessage())
	} else if st := c.GetStatus(); st != nil && st.GetCode() != 0 {
		res.HangupCause = model.SipCodeToHangupCause(st.GetCode())
		res.Decline = c.GetDecline().String() + ": " + st.GetMessage()
	} else if c.GetUser().GetDoNotCall() || c.GetWebitel().GetDoNotCall() || c.GetBot().GetDoNotCall() {
		res.HangupCause = model.SipCodeToHangupCause(603)
	}

	return res, nil
}
