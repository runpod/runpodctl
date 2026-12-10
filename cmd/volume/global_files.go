package volume

import (
	"fmt"
	"strings"

	"github.com/runpod/runpodctl/internal/api"
	"github.com/runpod/runpodctl/internal/clierr"

	"github.com/spf13/cobra"
)

var globalLsCmd = &cobra.Command{
	Use:   "ls <volume-id> [path]",
	Short: "list files on a global volume",
	Long: `list the files and folders directly under a path on a global volume, or with
--recursive every file under it. path defaults to the volume root. a folder's
path ends in "/" and its size and modifiedAt are null.`,
	Example: `  runpodctl global-volume ls abc123
  runpodctl global-volume ls abc123 models/ --recursive`,
	Args: cobra.RangeArgs(1, 2),
	RunE: runGlobalLs,
}

var globalRmCmd = &cobra.Command{
	Use:   "rm <volume-id> <path>",
	Short: "delete a file or folder on a global volume",
	Long: `delete a file on a global volume, or with --recursive a folder and everything
under it. a large folder takes several api calls; if one fails, running the
command again continues.`,
	Example: `  runpodctl global-volume rm abc123 models/model.safetensors
  runpodctl global-volume rm abc123 outputs/ --recursive`,
	Args: cobra.ExactArgs(2),
	RunE: runGlobalRm,
}

var (
	globalLsRecursive bool
	globalRmRecursive bool
)

func init() {
	globalLsCmd.Flags().BoolVar(&globalLsRecursive, "recursive", false, "list every file under path")
	globalRmCmd.Flags().BoolVar(&globalRmRecursive, "recursive", false, "delete a folder and everything under it")
}

// rmResult is printed when rm finishes.
type rmResult struct {
	VolumeID     string `json:"volumeId"`
	Path         string `json:"path"`
	DeletedCount int    `json:"deletedCount"`
}

func runGlobalLs(cmd *cobra.Command, args []string) error {
	dir := ""
	if len(args) == 2 {
		dir = folderPath(args[1])
	}
	client, err := api.NewClient()
	if err != nil {
		return err
	}
	files, err := client.ListGlobalVolumeFiles(args[0], dir, globalLsRecursive)
	if err != nil {
		return fmt.Errorf("failed to list files: %w", err)
	}
	return printResult(cmd, files)
}

// folderPath spells p the way the api lists a folder: relative to the volume
// root, with a trailing "/", and "" for the root itself.
func folderPath(p string) string {
	p = strings.TrimLeft(p, "/")
	if p != "" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

func runGlobalRm(cmd *cobra.Command, args []string) error {
	path := strings.TrimLeft(args[1], "/")
	if path == "" {
		return clierr.Usagef("path must name a file or folder, not the volume root")
	}
	client, err := api.NewClient()
	if err != nil {
		return err
	}
	deleted, err := deleteAll(func() (*api.GlobalVolumeFilesDeleted, error) {
		return client.DeleteGlobalVolumeFiles(args[0], path, globalRmRecursive)
	})
	if err != nil {
		return err
	}
	return printResult(cmd, &rmResult{VolumeID: args[0], Path: path, DeletedCount: deleted})
}

// deleteAll repeats del while the api reports more to delete and returns the
// total deleted. A call that reports more has deleted something, so one that
// has not ends rm instead of repeating it forever.
func deleteAll(del func() (*api.GlobalVolumeFilesDeleted, error)) (int, error) {
	total := 0
	for {
		res, err := del()
		if err != nil {
			if total > 0 {
				return total, fmt.Errorf("failed to delete files after deleting %d: %w", total, err)
			}
			return 0, fmt.Errorf("failed to delete files: %w", err)
		}
		total += res.DeletedCount
		if !res.HasMore {
			return total, nil
		}
		if res.DeletedCount == 0 {
			return total, &incompleteError{err: fmt.Errorf("the api stopped deleting with files left (%d deleted)", total)}
		}
	}
}
