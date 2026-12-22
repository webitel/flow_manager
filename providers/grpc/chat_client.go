package grpc

import (
	"context"
	"time"

	"github.com/webitel/flow_manager/model"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/metadata"

	gogrpc "github.com/webitel/flow_manager/gen/chat"
	chgrpc "github.com/webitel/flow_manager/gen/chat/messages"
)

var (
	ChatClientService = "webitel.chat.server"
	WatcherInterval   = 5 * 1000
)

type ChatClientConnection struct {
	id       string
	host     string
	client   *grpc.ClientConn
	api      gogrpc.ChatServiceClient
	contacts chgrpc.ContactLinkingServiceClient
	messages gogrpc.MessagesServiceClient
}

func NewChatClientConnection(id, url string) (*ChatClientConnection, error) {
	var err error
	connection := &ChatClientConnection{
		id:   id,
		host: url,
	}

	connection.client, err = grpc.Dial(
		url,
		grpc.WithInsecure(),
		grpc.WithBlock(),
		grpc.WithTimeout(time.Second*5),
		grpc.WithUnaryInterceptor(connection.UnaryClientInterceptor),
	)

	if err != nil {
		return nil, err
	}

	connection.api = gogrpc.NewChatServiceClient(connection.client)
	connection.messages = gogrpc.NewMessagesServiceClient(connection.client)
	connection.contacts = chgrpc.NewContactLinkingServiceClient(connection.client)

	return connection, nil
}

func (cc ChatClientConnection) UnaryClientInterceptor(ctx context.Context, method string, req interface{}, reply interface{}, conn *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	// Create a new context with the token and make the first request
	serviceCtx := metadata.AppendToOutgoingContext(ctx, model.HeaderFromServiceName, model.AppServiceName)
	return invoker(serviceCtx, method, req, reply, conn, opts...)
}

func (cc *ChatClientConnection) Name() string {
	return cc.id
}

func (cc *ChatClientConnection) Ready() bool {
	switch cc.client.GetState() {
	case connectivity.Idle, connectivity.Ready:
		return true
	}
	return false
}

// connected reports whether the node is actually reachable: an idle connection is dialed and awaited.
func (cc *ChatClientConnection) connected(ctx context.Context, wait time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()

	for {
		state := cc.client.GetState()
		switch state {
		case connectivity.Ready:
			return true
		case connectivity.Shutdown, connectivity.TransientFailure:
			return false
		case connectivity.Idle:
			cc.client.Connect()
		case connectivity.Connecting:
		}

		if !cc.client.WaitForStateChange(ctx, state) {
			return false
		}
	}
}

func (cc *ChatClientConnection) Close() error {
	return cc.client.Close()
}
