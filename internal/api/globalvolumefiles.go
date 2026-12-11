package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// The file and session token operations on a global volume exist only on
// graphql, where a global volume is a GlobalStoreBucket and its id the rest v2
// id.

// GlobalVolumeFile is one entry of a global volume listing. A directory's path
// ends in "/" and it has no size or modification time.
type GlobalVolumeFile struct {
	Path       string  `json:"path"`
	Type       string  `json:"type"`
	Size       *int64  `json:"size"`
	ModifiedAt *string `json:"modifiedAt"`
}

// GlobalVolumeFilesDeleted is the result of one delete call. HasMore means
// objects are left and the call should be repeated; a call that reports more
// has deleted something.
type GlobalVolumeFilesDeleted struct {
	DeletedCount int  `json:"deletedCount"`
	HasMore      bool `json:"hasMore"`
}

// GlobalVolumeAccess is what a session token allows: READ lists and downloads,
// WRITE also uploads and deletes.
type GlobalVolumeAccess string

// The session token access levels.
const (
	GlobalVolumeRead  GlobalVolumeAccess = "READ"
	GlobalVolumeWrite GlobalVolumeAccess = "WRITE"
)

// GlobalVolumeSessionToken is a short-lived s3 credential for one global
// volume, with the endpoint, bucket and region to use it with. It is a secret:
// never print or log it.
type GlobalVolumeSessionToken struct {
	AccessKeyID     string    `json:"accessKeyId"`
	SecretAccessKey string    `json:"secretAccessKey"`
	SessionToken    string    `json:"sessionToken"`
	EndpointURL     string    `json:"endpointUrl"`
	BucketName      string    `json:"bucketName"`
	Region          string    `json:"region"`
	ExpiresAt       time.Time `json:"expiresAt"`
}

// ListGlobalVolumeFiles lists the files and directories directly under dir,
// or with recursive every file under it. dir ends in "/" or is "" for the
// volume root.
func (c *Client) ListGlobalVolumeFiles(volumeID, dir string, recursive bool) ([]GlobalVolumeFile, error) {
	const query = `
		query GlobalVolumeFiles($input: GlobalStoreBucketGetFilesInput!, $pagination: PaginationInput) {
			globalStoreBucketGetFiles(input: $input, pagination: $pagination) {
				edges { path type size modifiedAt }
				pagination { hasNextPage nextCursor }
			}
		}
	`
	files := []GlobalVolumeFile{}
	pagination := map[string]any{}
	seen := map[string]bool{}
	for {
		var page struct {
			Edges      []GlobalVolumeFile `json:"edges"`
			Pagination struct {
				HasNextPage bool    `json:"hasNextPage"`
				NextCursor  *string `json:"nextCursor"`
			} `json:"pagination"`
		}
		input := globalVolumeFilesInput{BucketID: volumeID, Path: dir, Recursive: recursive}
		err := c.globalVolumeOperation(query, input, pagination, "globalStoreBucketGetFiles", &page)
		if err != nil {
			return nil, err
		}
		for _, f := range page.Edges {
			f.Type = strings.ToLower(f.Type)
			files = append(files, f)
		}
		// a page can be short or empty while more follow
		if !page.Pagination.HasNextPage {
			return files, nil
		}
		next := page.Pagination.NextCursor
		if next == nil || *next == "" {
			return nil, fmt.Errorf("the api reported more files under %q but no cursor to fetch them", dir)
		}
		if seen[*next] {
			return nil, fmt.Errorf("the api repeated page cursor %q while listing %q", *next, dir)
		}
		seen[*next] = true
		pagination["cursor"] = *next
	}
}

// DeleteGlobalVolumeFiles makes one delete call for a file, or with recursive
// a directory and everything under it.
func (c *Client) DeleteGlobalVolumeFiles(volumeID, path string, recursive bool) (*GlobalVolumeFilesDeleted, error) {
	const query = `
		mutation DeleteGlobalVolumeFiles($input: GlobalStoreBucketDeleteFilesInput!) {
			globalStoreBucketDeleteFiles(input: $input) { deletedCount hasMore }
		}
	`
	var result GlobalVolumeFilesDeleted
	input := globalVolumeFilesInput{BucketID: volumeID, Path: path, Recursive: recursive}
	err := c.globalVolumeOperation(query, input, nil, "globalStoreBucketDeleteFiles", &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// CreateGlobalVolumeSessionToken mints s3 credentials for a whole global
// volume, valid for the api's default lifetime of an hour.
func (c *Client) CreateGlobalVolumeSessionToken(volumeID string, access GlobalVolumeAccess) (*GlobalVolumeSessionToken, error) {
	const query = `
		mutation GlobalVolumeSessionToken($input: GlobalStoreBucketCreateSessionTokenInput!) {
			globalStoreBucketCreateSessionToken(input: $input) {
				accessKeyId secretAccessKey sessionToken endpointUrl bucketName region expiresAt
			}
		}
	`
	var token GlobalVolumeSessionToken
	input := globalVolumeTokenInput{BucketID: volumeID, Access: access}
	err := c.globalVolumeOperation(query, input, nil, "globalStoreBucketCreateSessionToken", &token)
	if err != nil {
		return nil, err
	}
	return &token, nil
}

// globalVolumeFilesInput is the input of the list and delete operations.
type globalVolumeFilesInput struct {
	BucketID  string `json:"bucketId"`
	Path      string `json:"path"`
	Recursive bool   `json:"recursive"`
}

// globalVolumeTokenInput is the input of the session token operation.
type globalVolumeTokenInput struct {
	BucketID string             `json:"bucketId"`
	Access   GlobalVolumeAccess `json:"access"`
}

// globalVolumeOperation runs one graphql operation with input and, for a
// listing, the page to fetch, and decodes data.<field> into out.
func (c *Client) globalVolumeOperation(query string, input, pagination any, field string, out any) error {
	data, err := c.graphqlRequest(query, struct {
		Input      any `json:"input"`
		Pagination any `json:"pagination,omitempty"`
	}{input, pagination})
	if err != nil {
		return err
	}
	var resp struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []struct {
			Message    string `json:"message"`
			Extensions struct {
				Code string `json:"code"`
			} `json:"extensions"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return fmt.Errorf("failed to parse response: %w", err)
	}
	if len(resp.Errors) > 0 {
		return globalVolumeError(resp.Errors[0].Message, resp.Errors[0].Extensions.Code)
	}
	raw := resp.Data[field]
	if len(raw) == 0 || string(raw) == "null" {
		return newGraphQLError("empty response for " + field)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("failed to parse response: %w", err)
	}
	return nil
}

// globalVolumeError maps the code in errors[0].extensions to the cli's error
// vocabulary. A code it does not know stays a graphql_error.
func globalVolumeError(message, code string) error {
	switch code {
	case "RESOURCE_NOT_FOUND":
		return NewNotFoundError("%s", message)
	case "INVALID_INPUT":
		return &APIError{Message: message, Code: codeForStatus(http.StatusBadRequest)}
	case "UNAUTHORIZED":
		return &APIError{Message: "the api key is not allowed to do this on the global volume: " + message, Code: codeForStatus(http.StatusForbidden)}
	case "GLOBAL_VOLUME_FILES_NOT_ENABLED":
		return &APIError{Message: "global volume file access is not enabled for this account", Code: codeForStatus(http.StatusForbidden)}
	}
	return newGraphQLError(message)
}
