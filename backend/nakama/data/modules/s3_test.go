package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// A store that is not Amazon S3 does not have to know the checksum headers
// that the library can add to a write. The clients send them only when the
// call needs one.
func TestS3WritesCarryNoExtraChecksum(t *testing.T) {
	var got http.Header
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
	}))
	defer store.Close()
	c := newS3Client(store.URL, "AKIDTEST", "secrettest")
	if _, err := c.PutObject(context.Background(), &s3.PutObjectInput{
		Bucket: aws.String("mello-media"), Key: aws.String("k"), Body: bytes.NewReader([]byte("body")),
	}); err != nil {
		t.Fatal(err)
	}
	for name, values := range got {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "x-amz-checksum") || strings.HasPrefix(lower, "x-amz-sdk-checksum") || lower == "x-amz-trailer" {
			t.Errorf("the write carries %s: %v", name, values)
		}
	}
}
