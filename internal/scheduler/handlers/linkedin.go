// internal/scheduler/handlers/linkedin.go
package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// ─────────────────────────────────────────────────────────────────────────────
// LINKEDIN PUBLISHER
// ─────────────────────────────────────────────────────────────────────────────
// Implements SocialPublisher for LinkedIn using the UGC Posts API.
//
// LinkedIn API flow:
//   1. We have the user's access token (fetched from connectors/oauth_tokens table)
//   2. We need the LinkedIn member URN ("urn:li:person:{id}") — stored when
//      the user connected their LinkedIn account (the connector stores platform_user_id)
//   3. POST to https://api.linkedin.com/v2/ugcPosts with the content
//   4. LinkedIn returns the post URN (e.g. "urn:li:ugcPost:12345") — store this
//      as platform_post_id in post_publish_results
// ─────────────────────────────────────────────────────────────────────────────

const (
	linkedInAPIBase     = "https://api.linkedin.com/v2"
	linkedInHTTPTimeout = 15 * time.Second
)

// LinkedInPublisher publishes posts to LinkedIn.
type LinkedInPublisher struct {
	httpClient *http.Client
}

// NewLinkedInPublisher creates a publisher with a sensible HTTP timeout.
func NewLinkedInPublisher() *LinkedInPublisher {
	return &LinkedInPublisher{
		httpClient: &http.Client{Timeout: linkedInHTTPTimeout},
	}
}

// Platform satisfies the SocialPublisher interface.
func (l *LinkedInPublisher) Platform() string {
	return "linkedin"
}

// Publish creates a LinkedIn UGC post on behalf of the user.
// accessToken is the user's LinkedIn OAuth2 access token.
// platformUserID is the LinkedIn member ID stored in social_connections.
func (l *LinkedInPublisher) Publish(ctx context.Context, post *WorkerPost, accessToken, platformUserID string) (string, error) {
	memberURN := fmt.Sprintf("urn:li:person:%s", platformUserID)

	shareContent := linkedInShareContent{
		ShareCommentary: linkedInShareCommentary{
			Text: post.Content,
		},
		ShareMediaCategory: "NONE",
	}

	// If there's media, we must register it and upload it directly to LinkedIn's servers.
	if len(post.Media) > 0 {
		firstMedia := post.Media[0]
		assetURN, err := l.uploadMediaToLinkedIn(ctx, firstMedia.URL, firstMedia.MediaType, memberURN, accessToken)
		if err != nil {
			return "", fmt.Errorf("linkedin asset upload failed: %w", err)
		}

		if firstMedia.MediaType == "video" {
			shareContent.ShareMediaCategory = "VIDEO"
		} else {
			shareContent.ShareMediaCategory = "IMAGE"
		}

		shareContent.Media = []linkedInMedia{
			{
				Status: "READY",
				Media:  assetURN,
			},
		}
	}

	// Build the UGC post request body.
	body := linkedInUGCPostRequest{
		Author:         memberURN,
		LifecycleState: "PUBLISHED",
		SpecificContent: linkedInSpecificContent{
			ShareContent: shareContent,
		},
		Visibility: linkedInVisibility{
			MemberNetworkVisibility: "PUBLIC",
		},
	}

	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("linkedin: marshal request body: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, linkedInAPIBase+"/ugcPosts", bytes.NewReader(bodyBytes))
	if err != nil {
		return "", fmt.Errorf("linkedin: build request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Restli-Protocol-Version", "2.0.0")

	resp, err := l.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("linkedin: HTTP request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("linkedin: read response body: %w", err)
	}

	if resp.StatusCode != http.StatusCreated {
		// Parse LinkedIn's error shape for a cleaner error message.
		var apiErr linkedInAPIError
		if jsonErr := json.Unmarshal(respBody, &apiErr); jsonErr == nil && apiErr.Message != "" {
			return "", fmt.Errorf("linkedin API error %d: %s", resp.StatusCode, apiErr.Message)
		}
		return "", fmt.Errorf("linkedin API error %d: %s", resp.StatusCode, string(respBody))
	}

	// The post URN is returned in the X-RestLi-Id response header.
	// e.g. "urn:li:ugcPost:7123456789012345678"
	platformPostID := resp.Header.Get("X-RestLi-Id")
	if platformPostID == "" {
		// Fall back: try to parse from body (some API versions return it there)
		var result struct {
			ID string `json:"id"`
		}
		if jsonErr := json.Unmarshal(respBody, &result); jsonErr == nil {
			platformPostID = result.ID
		}
	}

	return platformPostID, nil
}

func (l *LinkedInPublisher) uploadMediaToLinkedIn(ctx context.Context, mediaUrl string, mediaType string, memberURN string, accessToken string) (string, error) {
	// 1. Register Upload
	recipe := "urn:li:digitalmediaRecipe:feedshare-image"
	if mediaType == "video" {
		recipe = "urn:li:digitalmediaRecipe:feedshare-video"
	}

	regReq := linkedInRegisterUploadRequest{
		RegisterUploadRequest: struct {
			Recipes              []string `json:"recipes"`
			Owner                string   `json:"owner"`
			ServiceRelationships []struct {
				RelationshipType string `json:"relationshipType"`
				Identifier       string `json:"identifier"`
			} `json:"serviceRelationships"`
		}{
			Recipes: []string{recipe},
			Owner:   memberURN,
			ServiceRelationships: []struct {
				RelationshipType string `json:"relationshipType"`
				Identifier       string `json:"identifier"`
			}{
				{RelationshipType: "OWNER", Identifier: "urn:li:userGeneratedContent"},
			},
		},
	}

	regBodyBytes, _ := json.Marshal(regReq)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, linkedInAPIBase+"/assets?action=registerUpload", bytes.NewReader(regBodyBytes))
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Restli-Protocol-Version", "2.0.0")

	resp, err := l.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("register upload request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("failed to register upload, status %d: %s", resp.StatusCode, string(body))
	}

	var regResp linkedInRegisterUploadResponse
	if err := json.NewDecoder(resp.Body).Decode(&regResp); err != nil {
		return "", fmt.Errorf("decode register upload response: %w", err)
	}

	assetURN := regResp.Value.Asset
	uploadURL := regResp.Value.UploadMechanism.MediaUploadHttpRequest.UploadUrl
	if assetURN == "" || uploadURL == "" {
		return "", fmt.Errorf("missing asset or upload url in response")
	}

	// 2. Fetch media from Cloudinary (or external URL)
	mediaResp, err := http.Get(mediaUrl)
	if err != nil {
		return "", fmt.Errorf("failed to fetch media from url: %w", err)
	}
	defer mediaResp.Body.Close()
	if mediaResp.StatusCode != 200 {
		return "", fmt.Errorf("failed to fetch media, status %d", mediaResp.StatusCode)
	}

	// 3. Upload binary directly to LinkedIn
	uploadReq, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, mediaResp.Body)
	if err != nil {
		return "", fmt.Errorf("create upload request: %w", err)
	}
	uploadReq.Header.Set("Authorization", "Bearer "+accessToken)

	uploadResp, err := l.httpClient.Do(uploadReq)
	if err != nil {
		return "", fmt.Errorf("upload media to linkedin: %w", err)
	}
	defer uploadResp.Body.Close()

	if uploadResp.StatusCode >= 300 {
		body, _ := io.ReadAll(uploadResp.Body)
		return "", fmt.Errorf("failed to upload media to linkedin, status %d: %s", uploadResp.StatusCode, string(body))
	}

	return assetURN, nil
}

// ── LinkedIn API request/response shapes ─────────────────────────────────────

type linkedInUGCPostRequest struct {
	Author          string                  `json:"author"`
	LifecycleState  string                  `json:"lifecycleState"`
	SpecificContent linkedInSpecificContent `json:"specificContent"`
	Visibility      linkedInVisibility      `json:"visibility"`
}

type linkedInSpecificContent struct {
	ShareContent linkedInShareContent `json:"com.linkedin.ugc.ShareContent"`
}

type linkedInShareContent struct {
	ShareCommentary    linkedInShareCommentary `json:"shareCommentary"`
	ShareMediaCategory string                  `json:"shareMediaCategory"`
	Media              []linkedInMedia         `json:"media,omitempty"`
}

type linkedInMedia struct {
	Status      string `json:"status"`
	OriginalUrl string `json:"originalUrl,omitempty"`
	Media       string `json:"media,omitempty"` // Asset URN
}

type linkedInShareCommentary struct {
	Text string `json:"text"`
}

type linkedInVisibility struct {
	MemberNetworkVisibility string `json:"com.linkedin.ugc.MemberNetworkVisibility"`
}

type linkedInAPIError struct {
	Message          string `json:"message"`
	ServiceErrorCode int    `json:"serviceErrorCode"`
	Status           int    `json:"status"`
}

type linkedInRegisterUploadRequest struct {
	RegisterUploadRequest struct {
		Recipes              []string `json:"recipes"`
		Owner                string   `json:"owner"`
		ServiceRelationships []struct {
			RelationshipType string `json:"relationshipType"`
			Identifier       string `json:"identifier"`
		} `json:"serviceRelationships"`
	} `json:"registerUploadRequest"`
}

type linkedInRegisterUploadResponse struct {
	Value struct {
		Asset           string `json:"asset"`
		UploadMechanism struct {
			MediaUploadHttpRequest struct {
				UploadUrl string `json:"uploadUrl"`
			} `json:"com.linkedin.digitalmedia.uploading.MediaUploadHttpRequest"`
		} `json:"uploadMechanism"`
	} `json:"value"`
}
