package internal_test

import (
	"net/http"
	"os"
	"regexp"

	"github.com/MakeNowJust/heredoc"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/nikolalohinski/terraform-provider-freebox/internal"
	"github.com/nikolalohinski/terraform-provider-freebox/internal/mock"
	"github.com/onsi/gomega/ghttp"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Context("provider freebox", func() {
	var (
		server                *ghttp.Server
		endpoint              = new(string)
		httpProviderFactories = map[string]func() (tfprotov6.ProviderServer, error){
			"freebox": providerserver.NewProtocol6WithError(internal.NewProvider("test")()),
		}
	)
	BeforeEach(func() {
		server = ghttp.NewServer()
		DeferCleanup(server.Close)
		*endpoint = server.Addr()

		for _, key := range []string{"FREEBOX_ENDPOINT", "FREEBOX_VERSION", "FREEBOX_APP_ID", "FREEBOX_TOKEN"} {
			prev, hadPrev := os.LookupEnv(key)
			DeferCleanup(func(k, v string, existed bool) {
				if existed {
					_ = os.Setenv(k, v)
				} else {
					_ = os.Unsetenv(k)
				}
			}, key, prev, hadPrev)
		}
	})
	Context("when WithClient is called with a nil client", func() {
		It("should panic immediately", func() {
			Expect(func() {
				internal.NewProvider("test", internal.WithClient(nil))()
			}).To(PanicWith("WithClient: client must not be nil"))
		})
	})
	Context("when WithClient is provided a client", func() {
		It("should inject that exact client during Configure", func(ctx SpecContext) {
			injected := mock.New()
			p := internal.NewProvider("test", internal.WithClient(injected))()

			var schemaResp provider.SchemaResponse
			p.Schema(ctx, provider.SchemaRequest{}, &schemaResp)
			Expect(schemaResp.Diagnostics.HasError()).To(BeFalse())

			cfgType := schemaResp.Schema.Type().TerraformType(ctx)
			var configureResp provider.ConfigureResponse
			p.Configure(ctx, provider.ConfigureRequest{
				Config: tfsdk.Config{
					Raw: tftypes.NewValue(cfgType, map[string]tftypes.Value{
						"endpoint":    tftypes.NewValue(tftypes.String, nil),
						"api_version": tftypes.NewValue(tftypes.String, nil),
						"app_id":      tftypes.NewValue(tftypes.String, nil),
						"token":       tftypes.NewValue(tftypes.String, nil),
					}),
					Schema: schemaResp.Schema,
				},
			}, &configureResp)

			Expect(configureResp.Diagnostics).To(BeEmpty())
			Expect(configureResp.DataSourceData).To(BeIdenticalTo(injected))
			Expect(configureResp.ResourceData).To(BeIdenticalTo(injected))
		})
	})
	Context("when the endpoint is invalid", func() {
		It("should fail to initialize the provider", func() {
			resource.Test(GinkgoT(), resource.TestCase{
				IsUnitTest:               true,
				ProtoV6ProviderFactories: httpProviderFactories,
				Steps: []resource.TestStep{
					{
						Config: heredoc.Doc(`
							provider "freebox" {
								endpoint = <<-EOF
									/!\ This is not an endpoint /!\"
								EOF
							}

							// unused data source but placed here to be able to unit test the provider logic
							data "freebox_api_version" "metadata" {}
						`),
						ExpectError: regexp.MustCompile("can not build base url from endpoint"),
					},
				},
			})
		})
	})
	Context("when everything is configured with environment variables", func() {
		BeforeEach(func() {
			os.Setenv("FREEBOX_ENDPOINT", *endpoint)
			os.Setenv("FREEBOX_VERSION", "v0")
			os.Setenv("FREEBOX_APP_ID", "test")
			os.Setenv("FREEBOX_TOKEN", "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx")
			apiVersionHandler := ghttp.CombineHandlers(
				ghttp.VerifyHost(*endpoint),
				ghttp.VerifyRequest(http.MethodGet, "/api/v0/api_version"),
				ghttp.RespondWith(http.StatusOK, `{
					"box_model_name": "Freebox v7 (r1)",
					"api_base_url": "/api/",
					"https_port": 12345,
					"device_name": "Freebox Server",
					"https_available": true,
					"box_model": "fbxgw7-r1/full",
					"api_domain": "xxxxxxxx.fbxos.fr",
					"uid": "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
					"api_version": "11.1",
					"device_type": "FreeboxServer7,1"
				}`),
			)
			server.AppendHandlers(
				apiVersionHandler,
				apiVersionHandler,
				apiVersionHandler,
			)
		})
		It("should run successfully", func() {
			resource.Test(GinkgoT(), resource.TestCase{
				IsUnitTest:               true,
				ProtoV6ProviderFactories: httpProviderFactories,
				Steps: []resource.TestStep{
					{
						Config: heredoc.Doc(`
							provider "freebox" {}

							// unused data source but placed here to be able to unit test the provider logic
							data "freebox_api_version" "metadata" {}
						`),
						Check: resource.ComposeAggregateTestCheckFunc(
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "uid", "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "https_port", "12345"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "https_available", "true"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "box_model_name", "Freebox v7 (r1)"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "box_model", "fbxgw7-r1/full"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "api_domain", "xxxxxxxx.fbxos.fr"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "api_base_url", "/api/"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "api_version", "11.1"),
						),
					},
				},
			})
		})
	})
	Context("when endpoint and version are set from config", func() {
		BeforeEach(func() {
			os.Unsetenv("FREEBOX_ENDPOINT")
			os.Unsetenv("FREEBOX_VERSION")
			os.Unsetenv("FREEBOX_APP_ID")
			os.Unsetenv("FREEBOX_TOKEN")
			apiVersionHandler := ghttp.CombineHandlers(
				ghttp.VerifyHost(*endpoint),
				ghttp.VerifyRequest(http.MethodGet, "/api/v42/api_version"),
				ghttp.RespondWith(http.StatusOK, `{
					"box_model_name": "Freebox v7 (r1)",
					"api_base_url": "/api/",
					"https_port": 12345,
					"device_name": "Freebox Server",
					"https_available": true,
					"box_model": "fbxgw7-r1/full",
					"api_domain": "xxxxxxxx.fbxos.fr",
					"uid": "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
					"api_version": "11.1",
					"device_type": "FreeboxServer7,1"
				}`),
			)
			server.AppendHandlers(
				apiVersionHandler,
				apiVersionHandler,
				apiVersionHandler,
			)
		})
		It("should run successfully", func() {
			resource.Test(GinkgoT(), resource.TestCase{
				IsUnitTest:               true,
				ProtoV6ProviderFactories: httpProviderFactories,
				Steps: []resource.TestStep{
					{
						Config: heredoc.Doc(`
							provider "freebox" {
								endpoint 	 = "` + *endpoint + `"
								api_version  = "v42"
							}

							// unused data source but placed here to be able to unit test the provider logic
							data "freebox_api_version" "metadata" {}
						`),
						Check: resource.ComposeAggregateTestCheckFunc(
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "uid", "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "https_port", "12345"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "https_available", "true"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "box_model_name", "Freebox v7 (r1)"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "box_model", "fbxgw7-r1/full"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "api_domain", "xxxxxxxx.fbxos.fr"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "api_base_url", "/api/"),
							resource.TestCheckResourceAttr("data.freebox_api_version.metadata", "api_version", "11.1"),
						),
					},
				},
			})
		})
	})
})
