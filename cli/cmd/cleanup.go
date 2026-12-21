package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/odigos-io/odigos/api/k8sconsts"

	"github.com/odigos-io/odigos/cli/cmd/resources"
	cmdcontext "github.com/odigos-io/odigos/cli/pkg/cmd_context"
	"github.com/odigos-io/odigos/cli/pkg/cmdutil"
	"github.com/odigos-io/odigos/cli/pkg/confirm"
	"github.com/odigos-io/odigos/cli/pkg/kube"
	"github.com/odigos-io/odigos/cli/pkg/log"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8slabels "k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/spf13/cobra"
)

// cleanupCmd represents the cleanup command
var cleanupCmd = &cobra.Command{
	Use:   "cleanup",
	Short: `Remove Odigos Sources created by the user.`,
	Long: `This command removes all Odigos Source resources that were added by the user.
It runs as part of the cleanup job triggered during 'odigos uninstall'.
All other Odigos components and system resources are deleted automatically by Helm.`,
	Run: func(cmd *cobra.Command, args []string) {
		ctx := cmd.Context()
		client := cmdcontext.KubeClientFromContextOrExit(ctx)

		nsFlag, err := cmd.Flags().GetString("namespace")
		if err != nil {
			fmt.Printf("\033[31mERROR\033[0m Failed to read namespace flag: %s\n", err)
			os.Exit(1)
		}
		var ns string
		if nsFlag != "" {
			ns = nsFlag
		} else {
			ns, err = resources.GetOdigosNamespace(client, ctx)
			if err != nil && !resources.IsErrNoOdigosNamespaceFound(err) {
				fmt.Printf("\033[31mERROR\033[0m Failed to check if Odigos is already cleaned up: %s\n", err)
				os.Exit(1)
			}
		}

		if err != nil && !resources.IsErrNoOdigosNamespaceFound(err) {
			fmt.Printf("\033[31mERROR\033[0m Failed to check if Odigos is already cleaned up: %s\n", err)
			os.Exit(1)
		}
		odigosNsFound := !resources.IsErrNoOdigosNamespaceFound(err)

		if odigosNsFound {
			if !cmd.Flag("yes").Changed {
				fmt.Printf("About to cleanup Odigos from namespace %s\n", ns)
				confirmed, err := confirm.Ask("Are you sure?")
				if err != nil || !confirmed {
					fmt.Println("Aborting cleanup")
					return
				}
			}

			config, err := resources.GetCurrentConfig(ctx, client, ns)
			if err != nil {
				fmt.Println("Failed to get current Odigos configuration, assuming default values for cleanup...")
			}

			autoRolloutDisabled := false
			if config != nil {
				autoRolloutDisabled = config.Rollout != nil &&
					config.Rollout.AutomaticRolloutDisabled != nil &&
					*config.Rollout.AutomaticRolloutDisabled
			}

			// delete all sources, and wait for the pods to rollout without instrumentation
			// this is done before the instrumentor is removed, to ensure that the instrumentation is removed

			err = removeAllSources(ctx, client)
			if err != nil {
				fmt.Printf("\033[31mERROR\033[0m Failed to remove all sources for cleanup: %s\n", err)
				os.Exit(1)
			}
			if autoRolloutDisabled {
				fmt.Println("Odigos is configured to NOT rollout workloads automatically; existing pods will remain instrumented until a manual rollout is triggered.")
			} else if !cmd.Flag("no-wait").Changed {
				err = waitForPodsToRolloutWithoutInstrumentation(ctx, client)
				if err != nil {
					fmt.Printf("\033[31mERROR\033[0m Failed to wait for pods to rollout without instrumentation: %s\n", err)
					os.Exit(1)
				}
			}

			// If the user only wants to uninstall instrumentation, we exit here.
			// This flag being used by users who want to remove instrumentation without removing the entire Odigos setup,
			// And by cleanup jobs that runs as helm pre-uninstall hook before helm uninstall command.
			if cmd.Flag("instrumentation-only").Changed {
				fmt.Println("Cleaning up Odigos instrumentation resources... new approeach")
				// Node labels are added by the Odiglet, and since it's not managed by Helm, we need to clean them up here.
				cmdutil.CreateKubeResourceWithLogging(ctx, "Cleaning up Odigos node labels",
					client, ns, k8sconsts.OdigosSystemLabelKey, cleanupNodeOdigosLabels)
				fmt.Printf("\n\u001B[32mSUCCESS:\u001B[0m Odigos uninstalled instrumentation resources successfuly\n")
				return
			}

		} else {
			fmt.Println("Odigos is not installed in any namespace. cleaning up any other Odigos resources that might be left in the cluster...")
		}

	},
	Example: `
# Cleanup Odigos from the cluster in your kubeconfig active context.
odigos cleanup

# Cleanup Odigos without confirmation
odigos cleanup --yes

# Cleanup Odigos without waiting for pods to rollout without instrumentation
odigos cleanup --no-wait

`,
}

func init() {
	rootCmd.AddCommand(cleanupCmd)
	cleanupCmd.Flags().Bool("yes", false, "skip the confirmation prompt")
	cleanupCmd.Flags().Bool("no-wait", false, "skip waiting for pods to rollout without instrumentation")
	cleanupCmd.Flags().Bool("instrumentation-only", false, "only remove instrumentation from workloads, without removing the entire Odigos setup")
	cleanupCmd.Flags().StringP("namespace", "n", "", "namespace to uninstall Odigos from (overrides auto-detection)")

}

func removeAllSources(ctx context.Context, client *kube.Client) error {
	l := log.Print("Removing Odigos Sources...")
	sources, err := client.OdigosClient.Sources("").List(ctx, metav1.ListOptions{})
	if err != nil {
		if sources != nil && len(sources.Items) == 0 {
			// no sources found, nothing to do here
			l.Success()
			return nil
		}
		return err
	}

	var deleteErr error
	for _, i := range sources.Items {
		e := client.OdigosClient.Sources(i.Namespace).Delete(ctx, i.Name, metav1.DeleteOptions{})
		if e != nil && !apierrors.IsNotFound(e) {
			deleteErr = errors.Join(deleteErr, e)
		}
	}

	if deleteErr != nil {
		return deleteErr
	}

	// make sure all sources are deleted, this is required regardless of the --no-wait flag,
	// in order to make sure the Source CRD can be deleted later in the uninstall process.
	// failing to remove all the sources may cause the Source CRD to not get removed - since kubernetes
	// has a finalizer on a CRD, waiting for all the CR instances to be deleted before removing the CRD.
	pollErr := wait.PollUntilContextTimeout(ctx, 5*time.Second, 1*time.Minute, true, func(innerCtx context.Context) (bool, error) {
		sources, err := client.OdigosClient.Sources("").List(innerCtx, metav1.ListOptions{
			Limit: 1,
		})
		if err != nil {
			if apierrors.IsNotFound(err) {
				l.Success()
				return true, nil
			}
			return false, err
		}
		if len(sources.Items) == 0 {
			l.Success()
			return true, nil
		}
		// if the source is not marked for deletion, delete it
		// this can happen in race conditions where the initial list operation does not include freshly created sources
		// but we do see them here in the poll
		if sources.Items[0].DeletionTimestamp.IsZero() {
			client.OdigosClient.Sources(sources.Items[0].Namespace).Delete(innerCtx, sources.Items[0].Name, metav1.DeleteOptions{})
		}
		return false, nil
	})

	var returnErr error
	if pollErr != nil {
		if errors.Is(pollErr, context.DeadlineExceeded) {
			returnErr = fmt.Errorf("deadline exceeded for waiting sources to be deleted\n")
		} else if errors.Is(pollErr, context.Canceled) {
			returnErr = fmt.Errorf("canceled while waiting sources to be deleted\n")
		} else {
			returnErr = fmt.Errorf("error while waiting for sources to be deleted: %w\n", pollErr)
		}
	}
	return returnErr
}

func waitForPodsToRolloutWithoutInstrumentation(ctx context.Context, client *kube.Client) error {
	instrumentedPodReq, _ := k8slabels.NewRequirement(k8sconsts.OdigosAgentsMetaHashLabel, selection.Exists, []string{})
	fmt.Printf("Waiting for pods to rollout without instrumentation... this might take a while\n")

	pollErr := wait.PollUntilContextTimeout(ctx, 10*time.Second, 5*time.Minute, true, func(innerCtx context.Context) (bool, error) {
		pods, err := client.CoreV1().Pods("").List(innerCtx, metav1.ListOptions{
			LabelSelector: instrumentedPodReq.String(),
		})
		if err != nil {
			return false, err
		}
		if len(pods.Items) == 0 {
			l := log.Print("All pods rolled out without instrumentation")
			l.Success()
			return true, nil
		}
		log.Print(fmt.Sprintf("\tWaiting for %d pods to rollout without instrumentation...\n", len(pods.Items)))
		return false, nil
	})

	if pollErr != nil {
		if errors.Is(pollErr, context.DeadlineExceeded) {
			fmt.Printf("\033[33m!\tWARN\033[0m deadline exceeded for waiting pods to roll out cleanly, consider re-running uninstall or rollout the un cleaned workloads\n")
		}
		if errors.Is(pollErr, context.Canceled) {
			fmt.Printf("\033[33m!\tWARN\033[0m canceled while waiting pods to roll out cleanly\n")
		}
		return pollErr
	}
	return nil
}

func cleanupNodeOdigosLabels(ctx context.Context, client *kube.Client, ns, _ string) error {
	nodeSet := make(map[string]struct{})

	labelSelectors := []string{
		k8sconsts.OdigletOSSInstalledLabel,
		k8sconsts.OdigletEnterpriseInstalledLabel,
		k8sconsts.FirstInstrumentedPodAtNodeLabel,
	}
	for _, label := range labelSelectors {
		nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{
			LabelSelector: label,
		})
		if err != nil {
			return fmt.Errorf("failed to list nodes with %s: %w", label, err)
		}
		for _, node := range nodes.Items {
			nodeSet[node.Name] = struct{}{}
		}
	}

	for nodeName := range nodeSet {
		patchData := map[string]interface{}{
			"metadata": map[string]interface{}{
				"labels": map[string]interface{}{
					// Setting to `nil` removes the labels if exists, otherwise will ignore
					k8sconsts.OdigletOSSInstalledLabel:        nil,
					k8sconsts.OdigletEnterpriseInstalledLabel: nil,
					k8sconsts.FirstInstrumentedPodAtNodeLabel: nil,
				},
			},
		}

		patchBytes, err := json.Marshal(patchData)
		if err != nil {
			return fmt.Errorf("failed to marshal patch data: %w", err)
		}

		_, err = client.CoreV1().Nodes().Patch(ctx, nodeName, types.StrategicMergePatchType, patchBytes, metav1.PatchOptions{})
		if err != nil {
			return fmt.Errorf("failed to patch node %s: %w", nodeName, err)
		}
	}

	return nil
}
