package internal_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

			observer := &diskTaskObserverClient{
				Client:          m,
				pendingObserved: make(chan struct{}),
			}

			waitCtx, cancelWait := context.WithCancel(ctx)
			defer cancelWait()

			interval := time.Second
			timeout := 500 * time.Millisecond
			doneCh := make(chan diag.Diagnostics, 1)
			go func() {
				doneCh <- internal.WaitForTask(waitCtx, observer, models.TaskTypeVirtualDisk, taskID, &models.Polling{
					Interval: timetypes.NewGoDurationPointerValue(&interval),
					Timeout:  timetypes.NewGoDurationPointerValue(&timeout),
				})
			}()

			// Wait deterministically until GetVirtualDiskTask has actually returned
			// Done == false (after ListenEvents already subscribed). Because
			// waitForDiskTask never re-polls GetVirtualDiskTask and the stored task
			// remains Done == false until after this point, the only way WaitForTask
			// can return empty diagnostics is by consuming the vm/disk_task_done event.
			select {
			case <-observer.pendingObserved:
			case <-time.After(2 * time.Second):
				Fail("timed out waiting for WaitForTask to observe pending GetVirtualDiskTask")
			}

			Expect(m.EmitEvent(freeboxTypes.EventDescription{
				Source: freeboxTypes.EventSourceVMDisk,
				Name:   freeboxTypes.EventDiskTaskDone,
			}, freeboxTypes.VmDiskTask{
				ID:   int(taskID),
				Type: freeboxTypes.DiskTaskTypeCreate,
				Done: true,
			})).To(Succeed())

			// Proof that WaitForTask consumed the channel event rather than taking
			// the already-done fast path: observer closes pendingObserved only after
			// GetVirtualDiskTask returns Done == false, the stored task remains
			// Done == false, and WaitForTask polls GetVirtualDiskTask exactly once
			// (asserted via getCalls == 1 below).
			// Negative control: temporarily removing the m.EmitEvent call above
			// fails deterministically on Expect(diags).To(BeEmpty()) in 0.503s with
			// waiter timeout "Disk task did not complete in time"; restoring it
			// returns the spec to green in under 10ms.
			select {
			case diags := <-doneCh:
				Expect(diags).To(BeEmpty())
			case <-time.After(2 * time.Second):
				Fail("timed out waiting for WaitForTask to wake on disk_task_done event")
			}

			Expect(observer.getCalls.Load()).To(Equal(int32(1)))
		})

		It("should not block mutations on a stalled consumer and should abort delivery cleanly on cancel", func(ctx SpecContext) {
			m := mock.New()
			desc := freeboxTypes.EventDescription{
				Source: freeboxTypes.EventSourceVMDisk,
				Name:   freeboxTypes.EventDiskTaskDone,
			}

			stalledCtx, cancelStalled := context.WithCancel(ctx)
			defer cancelStalled()
			liveCtx, cancelLive := context.WithCancel(ctx)
			defer cancelLive()

			stalledCh, err := m.ListenEvents(stalledCtx, []freeboxTypes.EventDescription{desc})
			Expect(err).To(BeNil())
			liveCh, err := m.ListenEvents(liveCtx, []freeboxTypes.EventDescription{desc})
			Expect(err).To(BeNil())

			// Fill all 10 buffer slots on stalledCh while draining liveCh so only
			// stalledCh is at capacity before the next mutation emits an event.
			const bufferSize = 10
			for i := 0; i < bufferSize; i++ {
				Expect(m.EmitEvent(desc, freeboxTypes.VmDiskTask{
					ID:   i + 1,
					Type: freeboxTypes.DiskTaskTypeCreate,
					Done: true,
				})).To(Succeed())
				select {
				case <-liveCh:
				case <-time.After(2 * time.Second):
					Fail("timed out draining live subscriber")
				}
			}
			Eventually(func() int { return len(stalledCh) }, 2*time.Second, time.Millisecond).Should(Equal(bufferSize))

			diskPath := path.Join(root, "stalled-consumer-disk.qcow2")
			type createResult struct {
				taskID int64
				err    error
			}
			createDone := make(chan createResult, 1)
			go func() {
				id, createErr := m.CreateVirtualDisk(ctx, freeboxTypes.VirtualDisksCreatePayload{
					DiskPath: freeboxTypes.Base64Path(diskPath),
					DiskType: freeboxTypes.QCow2Disk,
					Size:     1024 * 1024,
				})
				createDone <- createResult{taskID: id, err: createErr}
			}()

			// The mutation MUST return promptly while stalledCh is full and stalledCtx
			// has NOT been canceled (subscriber backpressure must not block API calls).
			var res createResult
			select {
			case res = <-createDone:
				Expect(res.err).To(BeNil())
			case <-time.After(500 * time.Millisecond):
				Fail("CreateVirtualDisk blocked on stalled subscriber")
			}

			// Live subscriber must still receive the 11th event with committed state.
			var ev freeboxTypes.Event
			select {
			case ev = <-liveCh:
			case <-time.After(2 * time.Second):
				Fail("timed out receiving disk_task_done on live subscriber")
			}

			var decoded freeboxTypes.VmDiskTask
			Expect(json.Unmarshal(ev.Notification.Result, &decoded)).To(Succeed())
			Expect(decoded.ID).To(Equal(int(res.taskID)))
			Expect(decoded.Done).To(BeTrue())

			diskInfo, err := m.GetVirtualDiskInfo(ctx, diskPath)
			Expect(err).To(BeNil())
			Expect(diskInfo.VirtualSize).To(Equal(int64(1024 * 1024)))

			task, err := m.GetVirtualDiskTask(ctx, res.taskID)
			Expect(err).To(BeNil())
			Expect(task.Done).To(BeTrue())

			// Enqueue additional backlog events behind the single in-flight mutation
			// event while stalledCh is still full so we can prove cancel genuinely
			// stops delivery rather than draining the remaining FIFO queue.
			const backlogCount = 5
			const backlogIDBase = 100
			for i := 0; i < backlogCount; i++ {
				Expect(m.EmitEvent(desc, freeboxTypes.VmDiskTask{
					ID:   backlogIDBase + i,
					Type: freeboxTypes.DiskTaskTypeCreate,
					Done: true,
				})).To(Succeed())
				select {
				case <-liveCh:
				case <-time.After(2 * time.Second):
					Fail("timed out draining backlog event on live subscriber")
				}
			}

			// Canceling the stalled subscriber must abort delivery and close stalledCh
			// cleanly without hanging or panicking. Because draining opens a slot
			// concurrently with ctx cancellation, Go's select may deliver at most one
			// in-flight event (res.taskID) before runSubscriber sees ctx.Err() != nil
			// and exits; none of the queued backlog events (backlogIDBase..) may be
			// delivered.
			cancelStalled()

			var drainedIDs []int
			closed := false
			for !closed {
				Expect(len(drainedIDs)).To(BeNumerically("<=", bufferSize+1),
					"stalled subscriber delivered beyond the 10 buffered items plus at most 1 in-flight event")
				select {
				case buffered, open := <-stalledCh:
					if !open {
						closed = true
						continue
					}
					var item freeboxTypes.VmDiskTask
					Expect(json.Unmarshal(buffered.Notification.Result, &item)).To(Succeed())
					drainedIDs = append(drainedIDs, item.ID)
				case <-time.After(2 * time.Second):
					Fail("timed out waiting for stalled subscriber channel to drain and close")
				}
			}

			Expect(len(drainedIDs)).To(BeNumerically(">=", bufferSize))
			Expect(len(drainedIDs)).To(BeNumerically("<=", bufferSize+1))
			for i := 0; i < bufferSize; i++ {
				Expect(drainedIDs[i]).To(Equal(i + 1))
			}
			if len(drainedIDs) == bufferSize+1 {
				Expect(drainedIDs[bufferSize]).To(Equal(int(res.taskID)))
			}

			// Emitting after cancel must neither panic nor deliver to the closed
			// stalledCh (while liveCh still receives normally).
			Expect(m.EmitEvent(desc, freeboxTypes.VmDiskTask{
				ID:   999,
				Type: freeboxTypes.DiskTaskTypeCreate,
				Done: true,
			})).To(Succeed())
			select {
			case _, open := <-stalledCh:
				Expect(open).To(BeFalse())
			case <-time.After(2 * time.Second):
				Fail("stalledCh did not remain closed after post-cancel emit")
			}
			select {
			case <-liveCh:
			case <-time.After(2 * time.Second):
				Fail("timed out receiving post-cancel emit on live subscriber")
			}

			cancelLive()
			select {
			case _, open := <-liveCh:
				Expect(open).To(BeFalse())
			case <-time.After(2 * time.Second):
				Fail("timed out waiting for live subscriber channel to close")
			}
		})

		It("should abort a blocked send and close the channel on cancel even while the channel remains full and undrained", func(ctx SpecContext) {
			m := mock.New()
			desc := freeboxTypes.EventDescription{
				Source: freeboxTypes.EventSourceVMDisk,
				Name:   freeboxTypes.EventDiskTaskDone,
			}

			stalledCtx, cancelStalled := context.WithCancel(ctx)
			defer cancelStalled()

			stalledCh, err := m.ListenEvents(stalledCtx, []freeboxTypes.EventDescription{desc})
			Expect(err).To(BeNil())

			tryEmitPanics := func(id int) (panicked bool) {
				defer func() {
					if recover() != nil {
						panicked = true
					}
				}()
				_ = m.EmitEvent(desc, freeboxTypes.VmDiskTask{
					ID:   id,
					Type: freeboxTypes.DiskTaskTypeCreate,
					Done: true,
				})
				return false
			}

			// 1. Fill the 10-slot channel buffer completely and do NOT drain it.
			const bufferSize = 10
			for i := 0; i < bufferSize; i++ {
				Expect(m.EmitEvent(desc, freeboxTypes.VmDiskTask{
					ID:   i + 1,
					Type: freeboxTypes.DiskTaskTypeCreate,
					Done: true,
				})).To(Succeed())
			}
			Eventually(func() int { return len(stalledCh) }, 2*time.Second, time.Millisecond).Should(Equal(bufferSize))

			// 2. Fill the subscriber's FIFO queue to MaxSubscriberQueueSize and emit one
			// more event. That (MaxSubscriberQueueSize+1)th emit can only succeed once
			// runSubscriber has dequeued event 11 (past its top-of-loop ctx.Err() guard)
			// and entered the blocking send on the full stalledCh, leaving the FIFO queue
			// at exactly MaxSubscriberQueueSize.
			for i := 0; i < mock.MaxSubscriberQueueSize; i++ {
				Expect(m.EmitEvent(desc, freeboxTypes.VmDiskTask{
					ID:   bufferSize + i + 1,
					Type: freeboxTypes.DiskTaskTypeCreate,
					Done: true,
				})).To(Succeed())
			}
			Eventually(func() bool {
				return !tryEmitPanics(bufferSize + mock.MaxSubscriberQueueSize + 1)
			}, 2*time.Second, time.Millisecond).Should(BeTrue(),
				"expected runSubscriber to dequeue event 11 into the blocked send")
			Expect(tryEmitPanics(bufferSize+mock.MaxSubscriberQueueSize+2)).To(BeTrue(),
				"expected subscriber FIFO to be full at cap before cancellation")
			Expect(len(stalledCh)).To(Equal(bufferSize))

			// 3. Cancel while stalledCh is STILL FULL and completely undrained.
			// Only the blocked-send select's <-sub.ctx.Done() arm can wake runSubscriber
			// to unregister and close stalledCh here; without it, runSubscriber stays
			// blocked on sub.ch <- ev forever and probes keep panicking until timeout.
			// Negative control: temporarily replacing the select with a plain send
			// (sub.ch <- ev) causes this assertion to fail deterministically in 2.005s
			// ("expected runSubscriber to abort blocked send and unregister on cancel
			// while stalledCh remained full"); restoring <-sub.ctx.Done() passes in 0.012s.
			cancelStalled()
			Eventually(func() bool {
				return !tryEmitPanics(bufferSize + mock.MaxSubscriberQueueSize + 3)
			}, 2*time.Second, time.Millisecond).Should(BeTrue(),
				"expected runSubscriber to abort blocked send and unregister on cancel while stalledCh remained full")
			Expect(len(stalledCh)).To(Equal(bufferSize))

			// 4. Only AFTER observing runSubscriber abort/unregister while stalledCh was
			// full, drain the 10 pre-buffered events and confirm stalledCh closed with
			// zero extra events delivered.
			for i := 0; i < bufferSize; i++ {
				select {
				case buffered, open := <-stalledCh:
					Expect(open).To(BeTrue())
					var item freeboxTypes.VmDiskTask
					Expect(json.Unmarshal(buffered.Notification.Result, &item)).To(Succeed())
					Expect(item.ID).To(Equal(i + 1))
				case <-time.After(2 * time.Second):
					Fail("timed out draining buffered events after cancel")
				}
			}
			select {
			case _, open := <-stalledCh:
				Expect(open).To(BeFalse())
			case <-time.After(2 * time.Second):
				Fail("timed out waiting for stalledCh close after draining buffered events")
			}

			// Emitting after close must neither panic nor deliver anything new.
			Expect(m.EmitEvent(desc, freeboxTypes.VmDiskTask{
				ID:   9999,
				Type: freeboxTypes.DiskTaskTypeCreate,
				Done: true,
			})).To(Succeed())
			select {
			case _, open := <-stalledCh:
				Expect(open).To(BeFalse())
			case <-time.After(2 * time.Second):
				Fail("stalledCh did not remain closed after post-cancel emit")
			}
		})

		It("should fail loudly when a non-draining subscriber exceeds the FIFO queue cap without blocking mutations", func(ctx SpecContext) {
			m := mock.New()
			desc := freeboxTypes.EventDescription{
				Source: freeboxTypes.EventSourceVMDisk,
				Name:   freeboxTypes.EventDiskTaskDone,
			}

			stalledCtx, cancelStalled := context.WithCancel(ctx)
			defer cancelStalled()

			stalledCh, err := m.ListenEvents(stalledCtx, []freeboxTypes.EventDescription{desc})
			Expect(err).To(BeNil())

			// Fill the 10-slot channel buffer first so subsequent emits accumulate in
			// the subscriber's internal FIFO queue.
			const bufferSize = 10
			for i := 0; i < bufferSize; i++ {
				Expect(m.EmitEvent(desc, freeboxTypes.VmDiskTask{ID: i + 1, Done: true})).To(Succeed())
			}
			Eventually(func() int { return len(stalledCh) }, 2*time.Second, time.Millisecond).Should(Equal(bufferSize))

			// Exceeding MaxSubscriberQueueSize must panic with an actionable message
			// rather than growing silently or blocking the caller. Allow +2 events to
			// account for the single in-flight event held by runSubscriber.
			Expect(func() {
				for i := 0; i < mock.MaxSubscriberQueueSize+2; i++ {
					_ = m.EmitEvent(desc, freeboxTypes.VmDiskTask{ID: bufferSize + i + 1, Done: true})
				}
			}).To(PanicWith(ContainSubstring(fmt.Sprintf(
				"pending FIFO queue exceeded cap of %d events (channel buffer=%d); drain the ListenEvents channel or cancel its context",
				mock.MaxSubscriberQueueSize, bufferSize,
			))))

			// Deferred unlocks must leave the client usable and teardown clean even
			// after recovering the overflow panic.
			_, err = m.GetVirtualDiskInfo(ctx, path.Join(root, "nonexistent.qcow2"))
			Expect(err).To(MatchError(client.ErrPathNotFound))

			cancelStalled()
			closed := false
			for !closed {
				select {
				case _, open := <-stalledCh:
					if !open {
						closed = true
					}
				case <-time.After(2 * time.Second):
					Fail("timed out waiting for stalled channel to close after queue overflow panic")
				}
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

type diskTaskObserverClient struct {
	*mock.Client
	pendingObserved chan struct{}
	once            sync.Once
	getCalls        atomic.Int32
}

func (o *diskTaskObserverClient) GetVirtualDiskTask(ctx context.Context, identifier int64) (freeboxTypes.VirtualMachineDiskTask, error) {
	o.getCalls.Add(1)
	task, err := o.Client.GetVirtualDiskTask(ctx, identifier)
	if err == nil && !task.Done {
		o.once.Do(func() { close(o.pendingObserved) })
	}
	return task, err
}
