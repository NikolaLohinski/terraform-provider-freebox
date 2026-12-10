package internal_test

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nikolalohinski/free-go/client"
	freeboxTypes "github.com/nikolalohinski/free-go/types"
	"github.com/nikolalohinski/terraform-provider-freebox/internal"
	"github.com/nikolalohinski/terraform-provider-freebox/internal/mock"
	"github.com/nikolalohinski/terraform-provider-freebox/internal/models"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-timetypes/timetypes"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gstruct"
)

var _ = Context(`resource "freebox_virtual_disk" { ... }`, func() {
	type diskSpec struct {
		filepath string
		diskType string
		size     int
	}

	var (
		exampleDisk         diskSpec
		resourceName        string
		initialConfig       string
		originalvirtualSize int
	)

	BeforeEach(func(ctx SpecContext) {
		resourceName = "test-" + uuid.NewString() // prefix with test- so the name start with a letter

		originalvirtualSize = roundVirtualSize(randGenerator.Intn(2_000_000) + 1_000_000) // 1MB to 3MB
		exampleDisk = diskSpec{
			filepath: path.Join(root, existingDisk.directory, resourceName+".qcow2"),
			diskType: freeboxTypes.QCow2Disk,
			size:     originalvirtualSize,
		}
	})

	JustBeforeEach(func(ctx SpecContext) {
		initialConfig = providerBlock + `
			resource "freebox_virtual_disk" "` + resourceName + `" {
				path = "` + exampleDisk.filepath + `"
				type = "` + exampleDisk.diskType + `"
				virtual_size = ` + strconv.Itoa(originalvirtualSize) + `
				resize_from = null
			}
		`
	})

	Context("create and delete", func() {
		It("should create and delete the file with the defaults", func(ctx SpecContext) {
			resource.UnitTest(GinkgoT(), resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						Config: initialConfig,
						Check: resource.ComposeAggregateTestCheckFunc(
							resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", exampleDisk.filepath),
							resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", exampleDisk.diskType),
							resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(originalvirtualSize)),
							func(s *terraform.State) error {
								path := s.RootModule().Resources["freebox_virtual_disk."+resourceName].Primary.Attributes["path"]
								diskInfo, err := freeboxClient.GetVirtualDiskInfo(ctx, path)
								Expect(err).To(BeNil())
								Expect(diskInfo.Type).To(Equal(exampleDisk.diskType))
								Expect(diskInfo.VirtualSize).To(Equal(int64(originalvirtualSize)))
								Expect(diskInfo.ActualSize).To(BeNumerically(">", 0))

								sizeOnDisk, err := strconv.Atoi(s.RootModule().Resources["freebox_virtual_disk."+resourceName].Primary.Attributes["size_on_disk"])
								Expect(err).To(BeNil())
								Expect(sizeOnDisk).To(BeEquivalentTo(diskInfo.ActualSize))

								return nil
							},
						),
					},
				},
				CheckDestroy: func(s *terraform.State) error {
					_, err := freeboxClient.GetFileInfo(ctx, exampleDisk.filepath)
					Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", exampleDisk.filepath)

					return nil
				},
			})
		})

		Context("when the file already exists", func() {
			BeforeEach(func(ctx SpecContext) {
				task, err := freeboxClient.CopyFiles(ctx, []string{existingDisk.filepath}, exampleDisk.filepath, freeboxTypes.FileCopyModeSkip)
				Expect(err).To(BeNil())
				Expect(task.ID).ToNot(BeZero())

				DeferCleanup(func(ctx SpecContext) {
					Expect(freeboxClient.DeleteFileSystemTask(ctx, task.ID)).To(Succeed())
				})

				Eventually(func() freeboxTypes.FileSystemTask {
					task, err := freeboxClient.GetFileSystemTask(ctx, task.ID)
					Expect(err).To(BeNil())
					return task
				}, "1m").Should(gstruct.MatchFields(gstruct.IgnoreExtras, gstruct.Fields{
					"State": BeEquivalentTo(freeboxTypes.FileTaskStateDone),
				}))
			})

			It("should fail", func(ctx SpecContext) {
				errStr := (&client.APIError{
					Code: string(freeboxTypes.DiskTaskErrorExists),
				}).Error()

				resource.UnitTest(GinkgoT(), resource.TestCase{
					ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{
							Config: initialConfig,
							// Replace spaces with \s+ to match fixed-size error messages
							ExpectError: regexp.MustCompile(strings.ReplaceAll(regexp.QuoteMeta(errStr), " ", `\s+`)),
						},
					},
				})
			})
		})

		Context("when the resize_from is specified", func() {
			JustBeforeEach(func(ctx SpecContext) {
				initialConfig = terraformConfigWithAttribute("resize_from", existingDisk.filepath)(initialConfig)
				initialConfig = terraformConfigWithoutAttribute("type")(initialConfig)
			})

			It("should create the disk from the existing disk", func(ctx SpecContext) {
				resource.UnitTest(GinkgoT(), resource.TestCase{
					ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{
							Config: initialConfig,
							Check: resource.ComposeAggregateTestCheckFunc(
								resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", exampleDisk.filepath),
								func(s *terraform.State) error {
									path := s.RootModule().Resources["freebox_virtual_disk."+resourceName].Primary.Attributes["path"]
									diskInfo, err := freeboxClient.GetVirtualDiskInfo(ctx, path)
									Expect(err).To(BeNil())
									Expect(diskInfo.Type).To(Equal(freeboxTypes.QCow2Disk))
									Expect(diskInfo.VirtualSize).To(Equal(int64(originalvirtualSize)))
									Expect(diskInfo.ActualSize).To(BeNumerically(">", 0))

									sizeOnDisk, err := strconv.Atoi(s.RootModule().Resources["freebox_virtual_disk."+resourceName].Primary.Attributes["size_on_disk"])
									Expect(err).To(BeNil())
									Expect(sizeOnDisk).To(BeEquivalentTo(diskInfo.ActualSize))

									return nil
								},
							),
						},
					},
				})
			})
		})
	})

	Context("create, update and delete", func() {
		var newDisk diskSpec
		var newConfig string

		BeforeEach(func(ctx SpecContext) {
			newDisk = exampleDisk
		})

		JustBeforeEach(func(ctx SpecContext) {
			newConfig = initialConfig

			if newDisk.filepath != exampleDisk.filepath {
				newConfig = terraformConfigWithAttribute("path", newDisk.filepath)(newConfig)
			}
			if newDisk.diskType != exampleDisk.diskType {
				newConfig = terraformConfigWithAttribute("type", newDisk.diskType)(newConfig)
			}
			if newDisk.size != exampleDisk.size {
				newConfig = terraformConfigWithAttribute("virtual_size", strconv.Itoa(newDisk.size))(newConfig)
			}
		})

		Context("the type changes", func() {
			BeforeEach(func(ctx SpecContext) {
				newDisk.diskType = freeboxTypes.RawDisk

				Expect(newDisk.diskType).ToNot(Equal(exampleDisk.diskType))
			})

			Context("the size changes", func() {
				BeforeEach(func(ctx SpecContext) {
					newDisk.size = roundVirtualSize(newDisk.size + randGenerator.Intn(1_000_000) + 1_000_000) // +1MB to 2MB
				})
				Context("when the path changes", func() {
					BeforeEach(func(ctx SpecContext) {
						newDisk.filepath = exampleDisk.filepath + ".new"
					})
					It("recreates the disk", func(ctx SpecContext) {
						resource.UnitTest(GinkgoT(), resource.TestCase{
							ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
							Steps: []resource.TestStep{
								{
									Config: initialConfig,
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", exampleDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", exampleDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(exampleDisk.size)),
										checkDiskStateFunc(ctx, resourceName, exampleDisk.filepath),
									),
								},
								{
									Config: newConfig,
									ConfigPlanChecks: resource.ConfigPlanChecks{
										PreApply: []plancheck.PlanCheck{
											plancheck.ExpectResourceAction("freebox_virtual_disk."+resourceName, plancheck.ResourceActionReplace),
										},
									},
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", newDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", newDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(newDisk.size)),
										checkDiskStateFunc(ctx, resourceName, newDisk.filepath),
									),
								},
							},
							CheckDestroy: func(s *terraform.State) error {
								_, err := freeboxClient.GetFileInfo(ctx, exampleDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", exampleDisk.filepath)

								_, err = freeboxClient.GetFileInfo(ctx, newDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", newDisk.filepath)

								return nil
							},
						})
					})
				})
				Context("the path remains unchanged", func() {
					It("recreates the disk", func(ctx SpecContext) {
						resource.UnitTest(GinkgoT(), resource.TestCase{
							ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
							Steps: []resource.TestStep{
								{
									Config: initialConfig,
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", exampleDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", exampleDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(exampleDisk.size)),
										checkDiskStateFunc(ctx, resourceName, exampleDisk.filepath),
									),
								},
								{
									Config:             newConfig,
									ExpectNonEmptyPlan: false,
									ConfigPlanChecks: resource.ConfigPlanChecks{
										PreApply: []plancheck.PlanCheck{
											plancheck.ExpectResourceAction("freebox_virtual_disk."+resourceName, plancheck.ResourceActionReplace),
										},
									},
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", newDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", newDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(newDisk.size)),
										checkDiskStateFunc(ctx, resourceName, newDisk.filepath),
									),
								},
							},
							CheckDestroy: func(s *terraform.State) error {
								_, err := freeboxClient.GetFileInfo(ctx, exampleDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", exampleDisk.filepath)

								_, err = freeboxClient.GetFileInfo(ctx, newDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", newDisk.filepath)

								return nil
							},
						})
					})
				})
			})

			Context("the size remains unchanged", func() {
				Context("the path changes", func() {
					BeforeEach(func(ctx SpecContext) {
						newDisk.filepath = exampleDisk.filepath + ".new"
					})
					It("recreates the disk", func(ctx SpecContext) {
						resource.UnitTest(GinkgoT(), resource.TestCase{
							ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
							Steps: []resource.TestStep{
								{
									Config: initialConfig,
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", exampleDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", exampleDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(exampleDisk.size)),
										checkDiskStateFunc(ctx, resourceName, exampleDisk.filepath),
									),
								},
								{
									Config: newConfig,
									ConfigPlanChecks: resource.ConfigPlanChecks{
										PreApply: []plancheck.PlanCheck{
											plancheck.ExpectResourceAction("freebox_virtual_disk."+resourceName, plancheck.ResourceActionReplace),
										},
									},
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", newDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", newDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(newDisk.size)),
										checkDiskStateFunc(ctx, resourceName, newDisk.filepath),
									),
								},
							},
							CheckDestroy: func(s *terraform.State) error {
								_, err := freeboxClient.GetFileInfo(ctx, exampleDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", exampleDisk.filepath)

								_, err = freeboxClient.GetFileInfo(ctx, newDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", newDisk.filepath)

								return nil
							},
						})
					})
				})
				Context("the path remains unchanged", func() {
					It("recreates the disk", func(ctx SpecContext) {
						resource.UnitTest(GinkgoT(), resource.TestCase{
							ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
							Steps: []resource.TestStep{
								{
									Config: initialConfig,
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", exampleDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", exampleDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(exampleDisk.size)),
										checkDiskStateFunc(ctx, resourceName, exampleDisk.filepath),
									),
								},
								{
									Config: newConfig,
									ConfigPlanChecks: resource.ConfigPlanChecks{
										PreApply: []plancheck.PlanCheck{
											plancheck.ExpectResourceAction("freebox_virtual_disk."+resourceName, plancheck.ResourceActionReplace),
										},
									},
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", newDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", newDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(newDisk.size)),
										checkDiskStateFunc(ctx, resourceName, newDisk.filepath),
									),
								},
							},
							CheckDestroy: func(s *terraform.State) error {
								_, err := freeboxClient.GetFileInfo(ctx, exampleDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", exampleDisk.filepath)

								_, err = freeboxClient.GetFileInfo(ctx, newDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", newDisk.filepath)

								return nil
							},
						})
					})
				})
			})
		})

		Context("the type remains unchanged", func() {
			Context("the size changes", func() {
				BeforeEach(func(ctx SpecContext) {
					newDisk.size += 1024_000_000 // +1MB
				})
				Context("when the path changes", func() {
					BeforeEach(func(ctx SpecContext) {
						newDisk.filepath = exampleDisk.filepath + ".new"
					})

					It("move and resize the disk", func(ctx SpecContext) {
						resource.UnitTest(GinkgoT(), resource.TestCase{
							ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
							Steps: []resource.TestStep{
								{
									Config: initialConfig,
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", exampleDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", exampleDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(exampleDisk.size)),
										checkDiskStateFunc(ctx, resourceName, exampleDisk.filepath),
									),
								},
								{
									Config: newConfig,
									ConfigPlanChecks: resource.ConfigPlanChecks{
										PreApply: []plancheck.PlanCheck{
											plancheck.ExpectResourceAction("freebox_virtual_disk."+resourceName, plancheck.ResourceActionUpdate),
										},
									},
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", newDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", newDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(newDisk.size)),
										checkDiskStateFunc(ctx, resourceName, newDisk.filepath),
									),
								},
							},
							CheckDestroy: func(s *terraform.State) error {
								_, err := freeboxClient.GetFileInfo(ctx, exampleDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", exampleDisk.filepath)

								_, err = freeboxClient.GetFileInfo(ctx, newDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", newDisk.filepath)

								return nil
							},
						})
					})
				})
				Context("the path remains unchanged", func() {
					It("resize the disk", func(ctx SpecContext) {
						resource.UnitTest(GinkgoT(), resource.TestCase{
							ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
							Steps: []resource.TestStep{
								{
									Config: initialConfig,
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", exampleDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", exampleDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(exampleDisk.size)),
										checkDiskStateFunc(ctx, resourceName, exampleDisk.filepath),
									),
								},
								{
									Config:             newConfig,
									ExpectNonEmptyPlan: false,
									ConfigPlanChecks: resource.ConfigPlanChecks{
										PreApply: []plancheck.PlanCheck{
											plancheck.ExpectResourceAction("freebox_virtual_disk."+resourceName, plancheck.ResourceActionUpdate),
										},
									},
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", newDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", newDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(newDisk.size)),
										checkDiskStateFunc(ctx, resourceName, newDisk.filepath),
									),
								},
							},
							CheckDestroy: func(s *terraform.State) error {
								_, err := freeboxClient.GetFileInfo(ctx, exampleDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", exampleDisk.filepath)

								_, err = freeboxClient.GetFileInfo(ctx, newDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", newDisk.filepath)

								return nil
							},
						})
					})
				})
			})

			Context("the size remains unchanged", func() {
				Context("the path changes", func() {
					BeforeEach(func(ctx SpecContext) {
						newDisk.filepath = exampleDisk.filepath + ".new"
					})
					It("move the disk", func(ctx SpecContext) {
						resource.UnitTest(GinkgoT(), resource.TestCase{
							ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
							Steps: []resource.TestStep{
								{
									Config: initialConfig,
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", exampleDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", exampleDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(exampleDisk.size)),
										checkDiskStateFunc(ctx, resourceName, exampleDisk.filepath),
									),
								},
								{
									Config: newConfig,
									ConfigPlanChecks: resource.ConfigPlanChecks{
										PreApply: []plancheck.PlanCheck{
											plancheck.ExpectResourceAction("freebox_virtual_disk."+resourceName, plancheck.ResourceActionUpdate),
										},
									},
									Check: resource.ComposeAggregateTestCheckFunc(
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", newDisk.filepath),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", newDisk.diskType),
										resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(newDisk.size)),
										checkDiskStateFunc(ctx, resourceName, newDisk.filepath),
									),
								},
							},
							CheckDestroy: func(s *terraform.State) error {
								_, err := freeboxClient.GetFileInfo(ctx, exampleDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", exampleDisk.filepath)

								_, err = freeboxClient.GetFileInfo(ctx, newDisk.filepath)
								Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", newDisk.filepath)

								return nil
							},
						})
					})
				})
				Context("the path remains unchanged", func() {
					// It should not do anything
				})
			})
		})
	})

	Context("import and delete", func() {
		Context("the file exists", func() {
			BeforeEach(func(ctx SpecContext) {
				taskID, err := freeboxClient.CreateVirtualDisk(ctx, freeboxTypes.VirtualDisksCreatePayload{
					DiskPath: freeboxTypes.Base64Path(exampleDisk.filepath),
					Size:     int64(exampleDisk.size),
					DiskType: exampleDisk.diskType,
				})
				Expect(err).To(BeNil())
				second := time.Second
				minute := time.Minute
				Expect(internal.WaitForTask(ctx, freeboxClient, models.TaskTypeVirtualDisk, taskID, &models.Polling{
					Interval: timetypes.NewGoDurationPointerValue(&second),
					Timeout:  timetypes.NewGoDurationPointerValue(&minute),
				})).To(BeEmpty())
			})

			It("should work", func(ctx SpecContext) {
				resource.UnitTest(GinkgoT(), resource.TestCase{
					ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{
							Config:             initialConfig,
							ResourceName:       "freebox_virtual_disk." + resourceName,
							ImportState:        true,
							ImportStateId:      exampleDisk.filepath,
							ImportStatePersist: true,
							Check: resource.ComposeAggregateTestCheckFunc(
								resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "path", exampleDisk.filepath),
								resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "type", freeboxTypes.QCow2Disk),
								resource.TestCheckResourceAttr("freebox_virtual_disk."+resourceName, "virtual_size", strconv.Itoa(originalvirtualSize)),
							),
							Destroy: true,
						},
					},
					CheckDestroy: func(s *terraform.State) error {
						_, err := freeboxClient.GetFileInfo(ctx, exampleDisk.filepath)
						Expect(err).To(MatchError(client.ErrPathNotFound), "file %s should not exist", exampleDisk.filepath)

						return nil
					},
				})
			})
		})
	})

	Context("virtual disk task events", func() {
		It("should wake WaitForTask when a pending disk task completes via channel event", func(ctx SpecContext) {
			m := mock.New()
			const taskID int64 = 42
			m.SeedVirtualDiskTask(freeboxTypes.VirtualMachineDiskTask{
				ID:    taskID,
				Type:  freeboxTypes.DiskTaskTypeCreate,
				Done:  false,
				Error: false,
			})

			taskPolled := make(chan struct{})
			var once sync.Once
			m.SetErrorHook(func(_ context.Context, method string) error {
				if method == "GetVirtualDiskTask" {
					once.Do(func() { close(taskPolled) })
				}
				return nil
			})

			waitCtx, cancelWait := context.WithCancel(ctx)
			defer cancelWait()

			interval := time.Second
			timeout := 5 * time.Second
			doneCh := make(chan diag.Diagnostics, 1)
			go func() {
				doneCh <- internal.WaitForTask(waitCtx, m, models.TaskTypeVirtualDisk, taskID, &models.Polling{
					Interval: timetypes.NewGoDurationPointerValue(&interval),
					Timeout:  timetypes.NewGoDurationPointerValue(&timeout),
				})
			}()

			// Wait deterministically until ListenEvents has subscribed and GetVirtualDiskTask has been called.
			select {
			case <-taskPolled:
			case <-time.After(5 * time.Second):
				Fail("timed out waiting for WaitForTask to poll GetVirtualDiskTask")
			}

			m.SeedVirtualDiskTask(freeboxTypes.VirtualMachineDiskTask{
				ID:    taskID,
				Type:  freeboxTypes.DiskTaskTypeCreate,
				Done:  true,
				Error: false,
			})
			Expect(m.EmitEvent(freeboxTypes.EventDescription{
				Source: freeboxTypes.EventSourceVMDisk,
				Name:   freeboxTypes.EventDiskTaskDone,
			}, freeboxTypes.VmDiskTask{
				ID:   int(taskID),
				Type: freeboxTypes.DiskTaskTypeCreate,
				Done: true,
			})).To(Succeed())

			select {
			case diags := <-doneCh:
				Expect(diags).To(BeEmpty())
			case <-time.After(5 * time.Second):
				Fail("timed out waiting for WaitForTask to wake on disk_task_done event")
			}
		})

		It("should isolate event payloads across concurrent subscribers", func(ctx SpecContext) {
			m := mock.New()
			desc := freeboxTypes.EventDescription{
				Source: freeboxTypes.EventSourceVMDisk,
				Name:   freeboxTypes.EventDiskTaskDone,
			}

			subCtx, cancelSub := context.WithCancel(ctx)
			defer cancelSub()

			ch1, err := m.ListenEvents(subCtx, []freeboxTypes.EventDescription{desc})
			Expect(err).To(BeNil())
			ch2, err := m.ListenEvents(subCtx, []freeboxTypes.EventDescription{desc})
			Expect(err).To(BeNil())

			payload := freeboxTypes.VmDiskTask{
				ID:   7,
				Type: freeboxTypes.DiskTaskTypeCreate,
				Done: true,
			}
			Expect(m.EmitEvent(desc, payload)).To(Succeed())

			var ev1, ev2 freeboxTypes.Event
			select {
			case ev1 = <-ch1:
			case <-time.After(5 * time.Second):
				Fail("timed out receiving event on subscriber 1")
			}
			select {
			case ev2 = <-ch2:
			case <-time.After(5 * time.Second):
				Fail("timed out receiving event on subscriber 2")
			}

			// Mutating subscriber 1's payload buffer must not affect subscriber 2's copy.
			Expect(ev1.Notification.Result).ToNot(BeEmpty())
			ev1.Notification.Result[0] = 'X'

			var decoded freeboxTypes.VmDiskTask
			Expect(json.Unmarshal(ev2.Notification.Result, &decoded)).To(Succeed())
			Expect(decoded).To(Equal(payload))

			cancelSub()
			for _, ch := range []chan freeboxTypes.Event{ch1, ch2} {
				select {
				case _, open := <-ch:
					Expect(open).To(BeFalse())
				case <-time.After(5 * time.Second):
					Fail("timed out waiting for subscriber channel to close on context cancel")
				}
			}
		})
	})
})

func checkDiskStateFunc(ctx context.Context, resourceName, path string) func(s *terraform.State) error {
	return func(s *terraform.State) error {
		diskInfo, err := freeboxClient.GetVirtualDiskInfo(ctx, path)
		Expect(err).To(BeNil())

		state := s.RootModule().Resources["freebox_virtual_disk."+resourceName].Primary.Attributes

		diskType := state["type"]
		Expect(diskInfo.Type).To(BeEquivalentTo(diskType))

		virtualSize, err := strconv.Atoi(state["virtual_size"])
		Expect(err).To(BeNil())
		Expect(diskInfo.VirtualSize).To(BeEquivalentTo(virtualSize))

		sizeOnDisk, err := strconv.Atoi(state["size_on_disk"])
		Expect(err).To(BeNil())
		Expect(diskInfo.ActualSize).To(BeEquivalentTo(sizeOnDisk))

		return nil
	}
}

func roundVirtualSize(size int) int {
	mod := size % 8_192
	if mod == 0 {
		return size
	}
	return size + 8_192 - mod
}
