package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// TestClipShareCopyLiveMinIO runs the copy and the delete of a share against
// the local MinIO of the dev stack. It needs MELLO_S3_LIVE=1.
func TestClipShareCopyLiveMinIO(t *testing.T) {
	if os.Getenv("MELLO_S3_LIVE") != "1" {
		t.Skip("set MELLO_S3_LIVE=1 with the local MinIO up")
	}
	const bucket = "mello-clips"
	c := newS3Client("http://localhost:9000", "minioadmin", "minioadmin")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	src := fmt.Sprintf("crews/live-share-%d/g1.mp4", time.Now().UnixNano())
	_, dst := clipShareKeys(fmt.Sprintf("L%09d", time.Now().UnixNano()%1_000_000_000))
	t.Cleanup(func() {
		for _, k := range []string{src, dst} {
			if err := deleteObject(context.Background(), c, bucket, k); err != nil {
				t.Logf("cleanup %s: %v", k, err)
			}
		}
	})
	body := bytes.Repeat([]byte{7}, 3000)
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(src), Body: bytes.NewReader(body),
		ContentType: aws.String(gameClipVideoType), CacheControl: aws.String(gameClipCacheControl),
	}); err != nil {
		t.Fatalf("PutObject: %v", err)
	}

	if err := copyObject(ctx, c, bucket, src, dst, gameClipVideoType, clipShareCacheControl); err != nil {
		t.Fatal(err)
	}
	head, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(dst)})
	if err != nil {
		t.Fatalf("HeadObject of the copy: %v", err)
	}
	if got := aws.ToInt64(head.ContentLength); got != int64(len(body)) {
		t.Fatalf("copy length: got %d, want %d", got, len(body))
	}
	if got := aws.ToString(head.ContentType); got != gameClipVideoType {
		t.Fatalf("copy type: got %q", got)
	}
	// The copy has the short cache of a share, not the year of the clip.
	if got := aws.ToString(head.CacheControl); got != clipShareCacheControl {
		t.Fatalf("copy cache control: got %q, want %q", got, clipShareCacheControl)
	}

	// A copy of an object that is not there fails.
	if err := copyObject(ctx, c, bucket, src+".nope", dst+".nope", gameClipVideoType, clipShareCacheControl); err == nil {
		t.Fatal("a copy of a missing object must fail")
	}

	if err := deleteObject(ctx, c, bucket, dst); err != nil {
		t.Fatal(err)
	}
	if _, found, err := headObject(ctx, c, bucket, dst); err != nil || found {
		t.Fatalf("after the delete: found=%t err=%v", found, err)
	}
	// The original stays.
	if _, found, err := headObject(ctx, c, bucket, src); err != nil || !found {
		t.Fatalf("the original: found=%t err=%v", found, err)
	}
}
