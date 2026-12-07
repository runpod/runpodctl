package api

import (
	"context"
	"net/http"

	runpod "github.com/runpod/go-sdk/v2"
	"github.com/runpod/go-sdk/v2/lib/globalvolumes"
	"github.com/runpod/go-sdk/v2/lib/types"
)

// GlobalVolume is a global volume as rest v2 reports it. CreatedByUserID is
// null when the api does not know the creator.
//
// Responses are decoded into this type rather than the SDK's, which parses
// createdAt into a time.Time and would print it differently from what the api
// sent.
type GlobalVolume struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	CreatedAt       string  `json:"createdAt"`
	CreatedByUserID *string `json:"createdByUserId"`
}

// ListGlobalVolumes returns all global volumes
func (c *Client) ListGlobalVolumes() ([]GlobalVolume, error) {
	volumes := []GlobalVolume{}
	err := sdkAllPages("/global-volumes", func(cursor *string) (types.Pagination, error) {
		page, err := sdkCall[struct {
			GlobalVolumes []GlobalVolume   `json:"globalVolumes"`
			Pagination    types.Pagination `json:"pagination"`
		}](c, func(ctx context.Context, sdk *runpod.Client) (*http.Response, error) {
			return sdk.GlobalVolumes.ListGlobalVolumes(ctx, &globalvolumes.ListGlobalVolumesParams{Cursor: cursor})
		})
		if err != nil {
			return types.Pagination{}, err
		}
		volumes = append(volumes, page.GlobalVolumes...)
		return page.Pagination, nil
	})
	if err != nil {
		return nil, err
	}
	return volumes, nil
}

// GetGlobalVolume returns a single global volume by ID
func (c *Client) GetGlobalVolume(volumeID string) (*GlobalVolume, error) {
	if err := requireID(volumeID); err != nil {
		return nil, err
	}
	return sdkCall[GlobalVolume](c, func(ctx context.Context, sdk *runpod.Client) (*http.Response, error) {
		return sdk.GlobalVolumes.GetGlobalVolume(ctx, volumeID)
	})
}

// CreateGlobalVolume creates a new global volume
func (c *Client) CreateGlobalVolume(name string) (*GlobalVolume, error) {
	body := types.CreateGlobalVolumeRequest{Name: name}
	return sdkCall[GlobalVolume](c, func(ctx context.Context, sdk *runpod.Client) (*http.Response, error) {
		return sdk.GlobalVolumes.CreateGlobalVolume(ctx, body)
	})
}

// UpdateGlobalVolume renames a global volume
func (c *Client) UpdateGlobalVolume(volumeID, name string) (*GlobalVolume, error) {
	if err := requireID(volumeID); err != nil {
		return nil, err
	}
	body := types.UpdateGlobalVolumeRequest{Name: &name}
	return sdkCall[GlobalVolume](c, func(ctx context.Context, sdk *runpod.Client) (*http.Response, error) {
		return sdk.GlobalVolumes.UpdateGlobalVolume(ctx, volumeID, body)
	})
}

// DeleteGlobalVolume deletes a global volume
func (c *Client) DeleteGlobalVolume(volumeID string) error {
	if err := requireID(volumeID); err != nil {
		return err
	}
	_, err := c.sdkSend(func(ctx context.Context, sdk *runpod.Client) (*http.Response, error) {
		return sdk.GlobalVolumes.DeleteGlobalVolume(ctx, volumeID)
	})
	return err
}
