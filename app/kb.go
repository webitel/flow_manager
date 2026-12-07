package app

import (
	"context"
	"crypto/tls"
	"strconv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"

	"github.com/webitel/engine/pkg/wbt"

	"github.com/webitel/flow_manager/gen/kb"
)

// kbServiceName is the knowledge base service in the service discovery.
const kbServiceName = "webitel-kb"

// newKBRetrieval connects to kb with the client certificate and verifies kb's
// certificate by the service name.
func newKBRetrieval(consulAddr string, t *tls.Config) (*wbt.Client[kb.RetrievalClient], error) {
	var opts []wbt.Option

	if t != nil {
		conf := t.Clone()
		// The im client turns verification off on the shared config.
		conf.InsecureSkipVerify = false
		conf.ServerName = kbServiceName
		opts = append(opts, wbt.WithGrpcOptions(grpc.WithTransportCredentials(credentials.NewTLS(conf))))
	}

	return wbt.NewClient(consulAddr, kbServiceName, kb.NewRetrievalClient, opts...)
}

// KBSemanticSearch searches the knowledge base as the schema of the domain.
func (fm *FlowManager) KBSemanticSearch(ctx context.Context, domainID int64, req *kb.SemanticSearchRequest) (*kb.SemanticSearchResponse, error) {
	return fm.kbRetrieval.Api.SemanticSearch(kbDomainContext(ctx, domainID), req)
}

// kbDomainContext names the domain a schema calls kb in.
func kbDomainContext(ctx context.Context, domainID int64) context.Context {
	return metadata.NewOutgoingContext(ctx, metadata.Pairs("x-webitel-domain", strconv.FormatInt(domainID, 10)))
}
