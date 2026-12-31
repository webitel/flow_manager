package im

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/webitel/engine/pkg/wbt"
	"github.com/webitel/wlog"

	p "github.com/webitel/flow_manager/gen/im/api/gateway/v1"
	providers "github.com/webitel/flow_manager/gen/im/service/provider/v1"
	t "github.com/webitel/flow_manager/gen/im/service/thread/v1"
	v "github.com/webitel/flow_manager/gen/im/service/voip/v1"
	"github.com/webitel/flow_manager/model"
)

const (
	ServiceNameGateway = "im-gateway-service"
	ServiceNameThread  = "im-thread-service"
	ServiceNameAccount = "im-account-service"
)

type Client struct {
	consulAddr          string
	startOnce           sync.Once
	messageService      *wbt.Client[p.MessageClient]
	threadService       *wbt.Client[p.ThreadManagementClient]
	accountService      *wbt.Client[p.AccountClient]
	th                  *wbt.Client[t.ThreadManagementClient]
	identification      *wbt.Client[t.ContactIdentificationClient]
	facebookService     *wbt.Client[providers.FacebookServiceClient]
	viberService        *wbt.Client[providers.ViberServiceClient]
	customService       *wbt.Client[providers.CustomServiceClient]
	conversationService *wbt.Client[t.ConversationServiceClient]
	voipService         *wbt.Client[v.IdentityClient]
	log                 *wlog.Logger
	ctx                 context.Context
	tls                 *tls.Config
}

func NewClient(consulAddr string, log *wlog.Logger, t *tls.Config) *Client {
	cli := &Client{
		consulAddr: consulAddr,
		log:        log,
		tls:        t,
		ctx:        context.Background(),
	}

	return cli
}

func (cm *Client) Start() error {
	cm.log.Debug("starting " + ServiceNameGateway + " client")

	var err error

	cm.startOnce.Do(func() {
		var opts []wbt.Option

		if cm.tls != nil {
			cm.tls.InsecureSkipVerify = true
			opts = append(opts, wbt.WithGrpcOptions(
				grpc.WithTransportCredentials(credentials.NewTLS(cm.tls)),
			))
		}

		cm.messageService, err = wbt.NewClient(cm.consulAddr, ServiceNameGateway, p.NewMessageClient, opts...)
		if err != nil {
			return
		}
		cm.threadService, err = wbt.NewClient(cm.consulAddr, ServiceNameGateway, p.NewThreadManagementClient, opts...)
		if err != nil {
			return
		}

		if cm.accountService, err = wbt.NewClient(cm.consulAddr, ServiceNameGateway, p.NewAccountClient, opts...); err != nil {
			cm.log.Error("creating IM account service connection", wlog.Err(err))

			return
		}

		cm.th, err = wbt.NewClient(cm.consulAddr, ServiceNameThread, t.NewThreadManagementClient, opts...)
		if err != nil {
			return
		}

		if cm.identification, err = wbt.NewClient(cm.consulAddr, ServiceNameThread, t.NewContactIdentificationClient, opts...); err != nil {
			cm.log.Error("creating IM contact identification connection", wlog.Err(err))

			return
		}

		if cm.facebookService, err = wbt.NewClient(cm.consulAddr, ServiceNameGateway, providers.NewFacebookServiceClient, opts...); err != nil {
			cm.log.Error("creating IM facebook service connection", wlog.Err(err))
			return
		}

		if cm.viberService, err = wbt.NewClient(cm.consulAddr, ServiceNameGateway, providers.NewViberServiceClient, opts...); err != nil {
			cm.log.Error("creating IM viber service connection", wlog.Err(err))
			return
		}

		if cm.customService, err = wbt.NewClient(cm.consulAddr, ServiceNameGateway, providers.NewCustomServiceClient, opts...); err != nil {
			cm.log.Error("creating IM custom service connection", wlog.Err(err))
			return
		}

		if cm.conversationService, err = wbt.NewClient(
			cm.consulAddr,
			ServiceNameThread,
			t.NewConversationServiceClient,
			opts...,
		); err != nil {
			cm.log.Error("creating im thread service connection", wlog.Err(err))

			return
		}

		if cm.voipService, err = wbt.NewClient(
			cm.consulAddr,
			ServiceNameAccount,
			v.NewIdentityClient,
			opts...,
		); err != nil {
			cm.log.Error("creating im voip service connection", wlog.Err(err))

			return
		}
	})

	return err
}

func (cm *Client) BatchReportFlowLost(ctx context.Context, batch []*model.ReportFlowLost) *model.AppError {
	if len(batch) == 0 {
		return nil
	}

	r := make([]*t.ReportFlowLostRequest, len(batch))

	for i, b := range batch {
		r[i] = &t.ReportFlowLostRequest{
			ThreadId:       b.ThreadID,
			MemberId:       b.MemberID,
			ConversationId: b.ConversationID,
		}
	}

	if _, err := cm.conversationService.Api.BatchReportFlowLost(ctx, &t.BatchReportFlowLostRequest{
		Requests: r,
	}); err != nil {
		return model.NewAppError(
			"IM",
			"im.client.report_flow_batch.api",
			nil,
			err.Error(),
			http.StatusInternalServerError,
		)
	}

	return nil
}

// GetVoipContact resolves the IM contact to the SIP AOR to route a call to.
// Returns nil when the contact was not found.
// from is the caller identity ; nil - lookup only (the contact is declined).
func (cm *Client) GetVoipContact(ctx context.Context, domainId int64, id string, from *model.ImVoipPeer) (*v.Contact, error) {
	if cm.voipService == nil {
		return nil, fmt.Errorf("im voip service is not started")
	}

	r := &v.ContactRequest{
		Size: 1,
		Dc:   domainId,
		Id:   []string{id},
		From: voipInputPeer(from),
	}
	cm.log.Debug("get voip contact request: " + protojson.Format(r))

	res, err := cm.voipService.Api.GetContact(ctx, r)
	if err != nil {
		return nil, err
	}

	if len(res.GetData()) == 0 {
		return nil, nil
	}

	return res.GetData()[0], nil
}

func voipInputPeer(from *model.ImVoipPeer) *v.InputPeer {
	switch {
	case from == nil:
		return nil
	case from.SessionId != "":
		return &v.InputPeer{Kind: &v.InputPeer_SessionId{SessionId: from.SessionId}}
	case from.UserId != "":
		return &v.InputPeer{Kind: &v.InputPeer_User{User: &v.InputUser{Id: from.UserId, App: from.UserApp}}}
	case from.Id != "":
		return &v.InputPeer{Kind: &v.InputPeer_Id{Id: from.Id}}
	default:
		return nil
	}
}

func (cm *Client) Stop() {
	cm.log.Debug("stopping " + ServiceNameGateway + " client")
	_ = cm.messageService.Close()
	_ = cm.threadService.Close()

	if err := cm.accountService.Close(); err != nil {
		cm.log.Error("closing account service connection gracefully", wlog.Err(err))
	}

	if err := cm.facebookService.Close(); err != nil {
		cm.log.Error("closing facebook service connection gracefully", wlog.Err(err))
	}

	if err := cm.viberService.Close(); err != nil {
		cm.log.Error("closing viber service connection gracefully", wlog.Err(err))
	}

	if err := cm.customService.Close(); err != nil {
		cm.log.Error("closing custom service connection gracefully", wlog.Err(err))
	}

	if err := cm.conversationService.Close(); err != nil {
		cm.log.Error("closing conversation service gracefully", wlog.Err(err))
	}

	if cm.voipService != nil {
		if err := cm.voipService.Close(); err != nil {
			cm.log.Error("closing im voip service connection gracefully", wlog.Err(err))
		}
	}

	if cm.identification == nil {
		return
	}

	if err := cm.identification.Close(); err != nil {
		cm.log.Error("closing contact identification connection gracefully", wlog.Err(err))
	}
}
