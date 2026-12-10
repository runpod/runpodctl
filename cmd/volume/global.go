package volume

import (
	"fmt"

	"github.com/runpod/runpodctl/internal/api"
	"github.com/runpod/runpodctl/internal/output"

	"github.com/spf13/cobra"
)

// GlobalCmd is the global-volume command group
var GlobalCmd = &cobra.Command{
	Use:     "global-volume",
	Short:   "manage global volumes",
	Long:    "manage global volumes on runpod and the files on them, with your runpod api key only",
	Aliases: []string{"gv"},
}

var globalListCmd = &cobra.Command{
	Use:   "list",
	Short: "list all global volumes",
	Long:  "list all global volumes in your account",
	Args:  cobra.NoArgs,
	RunE:  runGlobalList,
}

var globalGetCmd = &cobra.Command{
	Use:   "get <volume-id>",
	Short: "get global volume details",
	Long:  "get details for a specific global volume by id",
	Args:  cobra.ExactArgs(1),
	RunE:  runGlobalGet,
}

var globalCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "create a new global volume",
	Long:  "create a new global volume",
	Args:  cobra.NoArgs,
	RunE:  runGlobalCreate,
}

var globalUpdateCmd = &cobra.Command{
	Use:   "update <volume-id>",
	Short: "rename a global volume",
	Long:  "rename an existing global volume",
	Args:  cobra.ExactArgs(1),
	RunE:  runGlobalUpdate,
}

// no rm alias, unlike network-volume delete: rm is the file command here
var globalDeleteCmd = &cobra.Command{
	Use:   "delete <volume-id>",
	Short: "delete a global volume",
	Long:  "delete a global volume by id. a volume mounted on a pod or serverless endpoint cannot be deleted",
	Args:  cobra.ExactArgs(1),
	RunE:  runGlobalDelete,
}

var (
	globalCreateName string
	globalUpdateName string
)

func init() {
	globalCreateCmd.Flags().StringVar(&globalCreateName, "name", "", "volume name (required)")
	globalUpdateCmd.Flags().StringVar(&globalUpdateName, "name", "", "new volume name (required)")
	// #nosec G104 -- both flags are defined just above, so MarkFlagRequired cannot fail
	globalCreateCmd.MarkFlagRequired("name") //nolint:errcheck // see the #nosec reason above
	// #nosec G104 -- see above
	globalUpdateCmd.MarkFlagRequired("name") //nolint:errcheck // see the #nosec reason above

	GlobalCmd.AddCommand(globalListCmd)
	GlobalCmd.AddCommand(globalGetCmd)
	GlobalCmd.AddCommand(globalCreateCmd)
	GlobalCmd.AddCommand(globalUpdateCmd)
	GlobalCmd.AddCommand(globalDeleteCmd)
	GlobalCmd.AddCommand(globalUploadCmd)
	GlobalCmd.AddCommand(globalDownloadCmd)
	GlobalCmd.AddCommand(globalLsCmd)
	GlobalCmd.AddCommand(globalRmCmd)
}

func runGlobalList(cmd *cobra.Command, _ []string) error {
	client, err := api.NewClient()
	if err != nil {
		return err
	}
	volumes, err := client.ListGlobalVolumes()
	if err != nil {
		return err
	}
	return printResult(cmd, volumes)
}

func runGlobalGet(cmd *cobra.Command, args []string) error {
	client, err := api.NewClient()
	if err != nil {
		return err
	}
	volume, err := client.GetGlobalVolume(args[0])
	if err != nil {
		return fmt.Errorf("failed to get volume: %w", err)
	}
	return printResult(cmd, volume)
}

func runGlobalCreate(cmd *cobra.Command, _ []string) error {
	client, err := api.NewClient()
	if err != nil {
		return err
	}
	volume, err := client.CreateGlobalVolume(globalCreateName)
	if err != nil {
		return fmt.Errorf("failed to create volume: %w", err)
	}
	return printResult(cmd, volume)
}

func runGlobalUpdate(cmd *cobra.Command, args []string) error {
	client, err := api.NewClient()
	if err != nil {
		return err
	}
	volume, err := client.UpdateGlobalVolume(args[0], globalUpdateName)
	if err != nil {
		return fmt.Errorf("failed to update volume: %w", err)
	}
	return printResult(cmd, volume)
}

func runGlobalDelete(cmd *cobra.Command, args []string) error {
	client, err := api.NewClient()
	if err != nil {
		return err
	}
	if err := client.DeleteGlobalVolume(args[0]); err != nil {
		return fmt.Errorf("failed to delete volume: %w", err)
	}
	return printResult(cmd, map[string]any{
		"deleted": true,
		"id":      args[0],
	})
}

func printResult(cmd *cobra.Command, data any) error {
	format := output.ParseFormat(cmd.Flag("output").Value.String())
	return output.Print(data, &output.Config{Format: format})
}
