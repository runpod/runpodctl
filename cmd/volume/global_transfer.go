package volume

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/runpod/runpodctl/internal/api"
	"github.com/runpod/runpodctl/internal/nvtransfer"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/spf13/cobra"
)

const globalTransferLong = `%s

needs only your runpod api key: the cli gets a short-lived s3 session token for
the volume and renews it before it expires.

` + resumeLong

var globalUploadCmd = &cobra.Command{
	Use:   "upload <volume-id> <local-path> [remote-path]",
	Short: "upload a file or folder to a global volume",
	Long: fmt.Sprintf(globalTransferLong, `upload a file or folder to a global volume.

remote-path defaults to the local name. a file uploaded to a remote path ending
in "/" keeps its name inside that folder; a folder's contents land under
remote-path. files whose remote copy has the same size and is not older are
skipped.`),
	Example: `  runpodctl global-volume upload abc123 ./model.safetensors models/
  runpodctl global-volume upload abc123 ./dataset datasets/dataset`,
	Args: cobra.RangeArgs(2, 3),
	RunE: runGlobalUpload,
}

var globalDownloadCmd = &cobra.Command{
	Use:   "download <volume-id> <remote-path> [local-path]",
	Short: "download a file or folder from a global volume",
	Long: fmt.Sprintf(globalTransferLong, `download a file or folder from a global volume.

remote-path is a folder when it ends in "/" or has files under it. local-path
defaults to the remote name; a file downloaded into an existing local folder
keeps its name. local files with the remote size that are not older than the
remote copy are skipped. use "/" as remote-path to download the whole volume.`),
	Example: `  runpodctl global-volume download abc123 models/model.safetensors
  runpodctl global-volume download abc123 outputs/ ./outputs`,
	Args: cobra.RangeArgs(2, 3),
	RunE: runGlobalDownload,
}

func init() {
	addTransferFlags(globalUploadCmd)
	addTransferFlags(globalDownloadCmd)
}

// tokenRefreshWindow is how long before a session token expires that the
// next request gets a new one.
const tokenRefreshWindow = 5 * time.Minute

func runGlobalUpload(cmd *cobra.Command, args []string) error {
	remote, err := uploadRemotePath(args)
	if err != nil {
		return err
	}
	return runGlobalTransfer(cmd, args[0], args[1], remote, api.GlobalVolumeWrite, (*nvtransfer.Volume).Upload)
}

func runGlobalDownload(cmd *cobra.Command, args []string) error {
	local := ""
	if len(args) == 3 {
		local = args[2]
	}
	return runGlobalTransfer(cmd, args[0], args[1], local, api.GlobalVolumeRead, (*nvtransfer.Volume).Download)
}

func runGlobalTransfer(cmd *cobra.Command, volumeID, src, dst string, access api.GlobalVolumeAccess, transfer transferFunc) error {
	if err := checkConcurrency(); err != nil {
		return err
	}
	client, err := api.NewClient()
	if err != nil {
		return err
	}
	mint := func() (*api.GlobalVolumeSessionToken, error) {
		return client.CreateGlobalVolumeSessionToken(volumeID, access)
	}
	token, err := mint()
	if err != nil {
		return fmt.Errorf("failed to get a session token: %w", err)
	}
	// the bucket's name is not the volume id, so messages name the volume
	vol := nvtransfer.Volume{
		Client:   nvtransfer.NewS3Client(token.EndpointURL, token.Region, sessionCredentials(token, mint)),
		Endpoint: token.EndpointURL,
		ID:       token.BucketName,
		Name:     volumeID,
	}
	return runEngine(cmd, &vol, &transferResult{VolumeID: volumeID}, src, dst, transfer, globalVolumeErrors)
}

// sessionCredentials hands out first, then mints a new token whenever the one
// in use is within tokenRefreshWindow of expiring, so a transfer can outlast
// any one token. A token for another endpoint or bucket fails the request:
// the upload state and the transfer's paths belong to the first.
func sessionCredentials(first *api.GlobalVolumeSessionToken, mint func() (*api.GlobalVolumeSessionToken, error)) aws.CredentialsProvider {
	next := first
	provider := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		// the cache runs one retrieve at a time, so next needs no lock
		token := next
		next = nil
		if token == nil {
			var err error
			if token, err = mint(); err != nil {
				return aws.Credentials{}, fmt.Errorf("renew the session token: %w", err)
			}
			if token.EndpointURL != first.EndpointURL || token.BucketName != first.BucketName {
				return aws.Credentials{}, errors.New("the renewed session token is for a different endpoint or bucket")
			}
		}
		return aws.Credentials{
			AccessKeyID:     token.AccessKeyID,
			SecretAccessKey: token.SecretAccessKey,
			SessionToken:    token.SessionToken,
			CanExpire:       true,
			Expires:         token.ExpiresAt,
		}, nil
	})
	return aws.NewCredentialsCache(provider, func(o *aws.CredentialsCacheOptions) {
		o.ExpiryWindow = tokenRefreshWindow
	})
}

// a global volume has no size, so it has no full-volume wording
var globalVolumeErrors = volumeErrors{rejected: rejectedSessionToken}

func rejectedSessionToken(status int, err error) string {
	return fmt.Sprintf("the global volume's s3 api rejected the session token (%d): %v", status, err)
}
