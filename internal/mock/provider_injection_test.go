package mock_test

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/terraform-provider-freebox/internal"
	"github.com/nikolalohinski/terraform-provider-freebox/internal/mock"
)

func emptyProviderConfig(t *testing.T, ctx context.Context, p provider.Provider) tfsdk.Config {
	t.Helper()

	var schemaResp provider.SchemaResponse
	p.Schema(ctx, provider.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("unexpected schema diagnostics: %v", schemaResp.Diagnostics)
	}

	raw := tftypes.NewValue(tftypes.Object{
		AttributeTypes: map[string]tftypes.Type{
			"endpoint":    tftypes.String,
			"api_version": tftypes.String,
			"app_id":      tftypes.String,
			"token":       tftypes.String,
		},
	}, map[string]tftypes.Value{
		"endpoint":    tftypes.NewValue(tftypes.String, nil),
		"api_version": tftypes.NewValue(tftypes.String, nil),
		"app_id":      tftypes.NewValue(tftypes.String, nil),
		"token":       tftypes.NewValue(tftypes.String, nil),
	})

	return tfsdk.Config{
		Raw:    raw,
		Schema: schemaResp.Schema,
	}
}

func TestNewProviderWithClient_InjectsClientWithoutToken(t *testing.T) {
	t.Setenv("FREEBOX_TOKEN", "")
	t.Setenv("FREEBOX_APP_ID", "")
	t.Setenv("FREEBOX_ENDPOINT", "")
	t.Setenv("FREEBOX_VERSION", "")

	ctx := context.Background()
	mockClient := mock.New()
	p := internal.NewProviderWithClient("test", mockClient)()

	var metaResp provider.MetadataResponse
	p.Metadata(ctx, provider.MetadataRequest{}, &metaResp)
	if metaResp.TypeName != "freebox" || metaResp.Version != "test" {
		t.Fatalf("unexpected metadata: %+v", metaResp)
	}

	if got := len(p.Resources(ctx)); got != 10 {
		t.Fatalf("expected 10 resources, got %d", got)
	}
	if got := len(p.DataSources(ctx)); got != 13 {
		t.Fatalf("expected 13 data sources, got %d", got)
	}

	var cfgResp provider.ConfigureResponse
	p.Configure(ctx, provider.ConfigureRequest{
		Config: emptyProviderConfig(t, ctx, p),
	}, &cfgResp)
	if cfgResp.Diagnostics.HasError() {
		t.Fatalf("unexpected configure diagnostics: %v", cfgResp.Diagnostics)
	}

	dsClient, ok := cfgResp.DataSourceData.(client.Client)
	if !ok {
		t.Fatalf("expected DataSourceData to implement client.Client, got %T", cfgResp.DataSourceData)
	}
	if dsClient != mockClient {
		t.Fatalf("DataSourceData did not match injected mock client")
	}

	resClient, ok := cfgResp.ResourceData.(client.Client)
	if !ok {
		t.Fatalf("expected ResourceData to implement client.Client, got %T", cfgResp.ResourceData)
	}
	if resClient != mockClient {
		t.Fatalf("ResourceData did not match injected mock client")
	}
}

func TestNewProvider_PreservesProductionBehavior(t *testing.T) {
	t.Setenv("FREEBOX_ENDPOINT", "http://127.0.0.1:1")
	t.Setenv("FREEBOX_VERSION", "v10")
	t.Setenv("FREEBOX_APP_ID", "test-app")
	t.Setenv("FREEBOX_TOKEN", "test-token")

	ctx := context.Background()
	p := internal.NewProvider("prod")()

	var cfgResp provider.ConfigureResponse
	p.Configure(ctx, provider.ConfigureRequest{
		Config: emptyProviderConfig(t, ctx, p),
	}, &cfgResp)
	if cfgResp.Diagnostics.HasError() {
		t.Fatalf("unexpected configure diagnostics: %v", cfgResp.Diagnostics)
	}

	if _, isMock := cfgResp.ResourceData.(*mock.Client); isMock {
		t.Fatalf("NewProvider should not produce a mock client")
	}
	if _, ok := cfgResp.ResourceData.(client.Client); !ok {
		t.Fatalf("expected ResourceData to implement client.Client, got %T", cfgResp.ResourceData)
	}
	if cfgResp.DataSourceData != cfgResp.ResourceData {
		t.Fatalf("expected DataSourceData and ResourceData to share the same client instance")
	}
}
