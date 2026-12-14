package im

import (
	"context"

	"github.com/webitel/flow_manager/model"
)

// GetVoipContact resolves the IM contact to call over SIP.
// Returns nil when the contact is not found.
func (s *server) GetVoipContact(ctx context.Context, domainId int64, id string) (*model.ImVoipContact, *model.AppError) {
	c, err := s.client.GetVoipContact(ctx, domainId, id)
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

	if st := c.GetStatus(); st != nil && st.GetCode() != 0 {
		res.HangupCause = model.SipCodeToHangupCause(st.GetCode())
	} else if c.GetUser().GetDoNotCall() || c.GetWebitel().GetDoNotCall() || c.GetBot().GetDoNotCall() {
		res.HangupCause = model.SipCodeToHangupCause(603)
	}

	return res, nil
}
