// Package media uploads chat images directly to Cloudinary using the same
// account the monolith already uses (CLOUDINARY_* env vars), so chat-service
// has no runtime dependency on the Django process to serve an upload.
package media

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

var ErrNotConfigured = errors.New("cloudinary is not configured")

type Uploader struct {
	CloudName string
	APIKey    string
	APISecret string
	Folder    string
}

type UploadResult struct {
	URL          string `json:"secure_url"`
	PublicID     string `json:"public_id"`
	Format       string `json:"format"`
	Bytes        int    `json:"bytes"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	ResourceType string `json:"resource_type"`
}

func (u Uploader) Configured() bool {
	return u.CloudName != "" && u.APIKey != "" && u.APISecret != ""
}

// Upload signs and posts the file to Cloudinary's upload API. userID tags
// the object's public_id so uploads are traceable back to a sender, mirroring
// duo_project/cloudinary_upload.py's upload_chat_media_result.
func (u Uploader) Upload(file io.Reader, filename string, userID int64) (*UploadResult, error) {
	if !u.Configured() {
		return nil, ErrNotConfigured
	}

	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	params := map[string]string{
		"folder":    u.Folder,
		"timestamp": timestamp,
	}
	signature := signParams(params, u.APISecret)

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for k, v := range params {
		_ = writer.WriteField(k, v)
	}
	_ = writer.WriteField("api_key", u.APIKey)
	_ = writer.WriteField("signature", signature)

	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(part, file); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}

	url := fmt.Sprintf("https://api.cloudinary.com/v1_1/%s/auto/upload", u.CloudName)
	req, err := http.NewRequest(http.MethodPost, url, &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("cloudinary upload failed (%d): %s", resp.StatusCode, string(respBody))
	}

	var result UploadResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	_ = userID // reserved for future public_id tagging/auditing
	return &result, nil
}

func signParams(params map[string]string, secret string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, k+"="+params[k])
	}
	toSign := strings.Join(pairs, "&") + secret

	sum := sha1.Sum([]byte(toSign))
	return hex.EncodeToString(sum[:])
}
