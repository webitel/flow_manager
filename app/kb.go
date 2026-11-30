package app

import (
	"context"
	"crypto/tls"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"

	"github.com/webitel/engine/pkg/wbt"

	"github.com/webitel/flow_manager/gen/kb"
)

// kbServiceName is the knowledge base service in the service discovery.
const kbServiceName = "webitel-kb"

// newKBRetrieval connects to kb with the client certificate.
func newKBRetrieval(consulAddr string, t *tls.Config) (*wbt.Client[kb.RetrievalClient], error) {
	var opts []wbt.Option

	if t != nil {
		conf := t.Clone()
		conf.InsecureSkipVerify = true //nolint:gosec // services are found by address
		opts = append(opts, wbt.WithGrpcOptions(grpc.WithTransportCredentials(credentials.NewTLS(conf))))
	}

	return wbt.NewClient(consulAddr, kbServiceName, kb.NewRetrievalClient, opts...)
}

// KBSemanticSearch searches the knowledge base as the schema of the domain.
func (fm *FlowManager) KBSemanticSearch(ctx context.Context, domainID int64, schemaID int, req *kb.SemanticSearchRequest) (*kb.SemanticSearchResponse, error) {
	return fm.kbRetrieval.Api.SemanticSearch(kbSchemaContext(ctx, domainID, schemaID), req)
}

// kbSchemaContext names the schema the call is made for.
func kbSchemaContext(ctx context.Context, domainID int64, schemaID int) context.Context {
	return metadata.NewOutgoingContext(ctx, metadata.New(map[string]string{
		"x-webitel-type":   "schema",
		"x-webitel-schema": fmt.Sprintf("%d.%d", domainID, schemaID),
	}))
}
