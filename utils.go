package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Store the R2 endpoint, credentials, and archive location used to sign media links.
var r2Endpoint *url.URL
var r2KeyID string
var r2Secret string
var r2Bucket string
var r2Prefix string

func downloadProps(properties map[string]any) error {
	// Refresh archived media links in properties using the same signing time.
	now := time.Now().UTC()
	for _, field := range []string{"gcs_image_original_url", "gcs_youtubedl_url", "gcs_webm", "gcs_webm_thumb"} {
		stored, _ := properties[field].(string)
		if stored == "" {
			continue
		}

		// Recover the object filename without retaining the stored URL's host or signature.
		parsed, err := url.Parse(stored)
		if err != nil {
			return fmt.Errorf("invalid archived URL in %s: %w", field, err)
		}
		segments := strings.Split(parsed.EscapedPath(), "/")
		filename, err := url.PathUnescape(segments[len(segments)-1])
		if err != nil {
			return fmt.Errorf("invalid archived filename in %s: %w", field, err)
		}
		properties[field] = signedR2URL(filename, now)
	}
	return nil
}

func signedR2URL(filename string, now time.Time) string {
	// Locate filename under the configured archive prefix and bucket at the R2 endpoint.
	objectKey := filename
	if r2Prefix != "" {
		objectKey = r2Prefix + "/" + filename
	}
	objectURL := *r2Endpoint
	objectURL.Path = strings.TrimRight(objectURL.Path, "/") + "/" + r2Bucket + "/" + objectKey

	// Encode objectURL's path for signing without changing slashes in the object key.
	segments := strings.Split(objectURL.Path, "/")
	for i, segment := range segments {
		segments[i] = strings.ReplaceAll(url.QueryEscape(segment), "+", "%20")
	}
	objectURL.RawPath = strings.Join(segments, "/")

	// Set objectURL's signing credentials, timestamp, and one-hour expiry for the auto region.
	now = now.UTC()
	date := now.Format("20060102")
	scope := date + "/auto/s3/aws4_request"
	query := url.Values{
		"X-Amz-Algorithm":     {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential":    {r2KeyID + "/" + scope},
		"X-Amz-Date":          {now.Format("20060102T150405Z")},
		"X-Amz-Expires":       {"3600"},
		"X-Amz-SignedHeaders": {"host"},
	}
	objectURL.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")

	// Bind the GET method, object path, query, and host into stringToSign.
	canonicalRequest := "GET\n" + objectURL.EscapedPath() + "\n" + objectURL.RawQuery +
		"\nhost:" + objectURL.Host + "\n\nhost\nUNSIGNED-PAYLOAD"
	requestHash := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := "AWS4-HMAC-SHA256\n" + now.Format("20060102T150405Z") + "\n" + scope + "\n" + hex.EncodeToString(requestHash[:])

	// Derive the signing key from the R2 secret, date, region, and S3 service.
	dateKey := hmacSHA256([]byte("AWS4"+r2Secret), date)
	regionKey := hmacSHA256(dateKey, "auto")
	serviceKey := hmacSHA256(regionKey, "s3")
	signingKey := hmacSHA256(serviceKey, "aws4_request")

	// Append the signature to objectURL to authorize downloading this archived file.
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))
	objectURL.RawQuery += "&X-Amz-Signature=" + signature
	return objectURL.String()
}

func hmacSHA256(key []byte, text string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(text))
	return mac.Sum(nil)
}
