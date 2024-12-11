package housekeeping

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	gs "cloud.google.com/go/storage"
	"github.com/googleapis/gax-go/v2"
	"google.golang.org/api/iterator"
)

// OffloadingStorageClient defines the interface for operations required to interact with offloading storage.
// This interface can be extended to support additional types of storage systems as needed.
type OffloadingStorageClient interface {
	Upload(ctx context.Context, path string, bucketPrefix string) error
	TryDelete(ctx context.Context, bucketPrefix string, objects []string) map[string]error
	HasObjects(ctx context.Context, bucketPrefix string) (bool, error)
	List(ctx context.Context, bucketPrefix string) ([]string, error)
	Download(ctx context.Context, bucketPath string, localPath string) error
}

// OffloadingStorageGcpClient is the implementation of OffloadingStorageClient for GCP.
type OffloadingStorageGcpClient struct {
	bucketClient *gs.BucketHandle
}

// NewOffloadingStorageGcpClient initializes and returns a new GCP bucket client
// to facilitate bucket operations such as uploading, listing, and deleting objects.
func NewOffloadingStorageGcpClient(client *gs.Client, bucket string) *OffloadingStorageGcpClient {
	bucketClient := client.Bucket(bucket)
	return &OffloadingStorageGcpClient{
		bucketClient: bucketClient,
	}
}

// Upload uploads a file to the GCP bucket under the specified bucketPrefix.
// The source file is located on the local file system at the provided path.
func (r *OffloadingStorageGcpClient) Upload(ctx context.Context, path string, bucketPrefix string) error {
	// Use context timeouts to set an overall deadline for the operation, including all potential retries.
	// Having a cancelable context is critical here because the retry mechanism does not have a maximum
	// retry count and will continue retrying until the context is explicitly canceled.
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open file: %w", err)
	}
	objectPath := fmt.Sprintf("%s/%s", bucketPrefix, filepath.Base(path))

	o := r.bucketClient.Object(objectPath).Retryer(
		// Use WithBackoff to control the timing of the exponential backoff.
		gs.WithBackoff(gax.Backoff{
			Max: 3 * time.Second,
		}),
		// We use preconditions when uploading objects to prevent race conditions.
		// This approach is categorized as "Conditionally idempotent" based on the guidelines at:
		// https://cloud.google.com/storage/docs/retry-strategy#idempotency-operations
		gs.WithPolicy(gs.RetryIdempotent),
	)

	// Preconditions are used here to prevent race conditions.
	// We want to make sure that no object with the same name is being uploaded concurrently.
	o = o.If(gs.Conditions{DoesNotExist: true})
	wc := o.NewWriter(ctx)
	_, err = io.Copy(wc, file)
	if err != nil {
		return fmt.Errorf("copy local file to object writer: %w", err)
	}
	if err := wc.Close(); err != nil {
		return fmt.Errorf("close object writer: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close local file writer: %w", err)
	}
	return nil
}

// TryDelete attempts to delete given objects within the specified bucketPrefix.
// It employs a retry mechanism to ensure objects are deleted with best-effort.
func (r *OffloadingStorageGcpClient) TryDelete(ctx context.Context, bucketPrefix string, objects []string) map[string]error {
	res := make(map[string]error)
	if len(objects) == 0 {
		return res
	}

	// Use context timeouts to set an overall deadline for the operation, including all potential retries.
	// Having a cancelable context is critical here because the retry mechanism does not have a maximum
	// retry count and will continue retrying until the context is explicitly canceled.
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	wg := sync.WaitGroup{}
	type deleteResult struct {
		object string
		err    error
	}
	resCh := make(chan deleteResult, len(objects))

	// In the context of inactive repo offloading, the number of objects are expected to be small.
	// Therefore, we can afford to use a goroutine for each object.
	for _, object := range objects {
		wg.Add(1)
		objectPath := fmt.Sprintf("%s/%s", bucketPrefix, filepath.Base(object))
		go func(obj string) {
			defer wg.Done()
			o := r.bucketClient.Object(obj).Retryer(
				// Use WithBackoff to control the timing of the exponential backoff.
				gs.WithBackoff(gax.Backoff{
					Max: 5 * time.Second,
				}),
				// Delete an object with ifGenerationMatch is categorized as "Conditionally idempotent"
				// based on the guidelines at: https://cloud.google.com/storage/docs/retry-strategy#idempotency-operations
				gs.WithPolicy(gs.RetryIdempotent),
			)

			// Set a generation-match precondition to avoid potential race
			// conditions and data corruptions. The request to delete the file is aborted
			// if the object's generation number does not match your precondition.
			attrs, err := o.Attrs(ctx)
			if err != nil {
				resCh <- deleteResult{object: obj, err: err}
				return
			}
			o = o.If(gs.Conditions{GenerationMatch: attrs.Generation})
			err = o.Delete(ctx)
			resCh <- deleteResult{object: obj, err: err}
		}(objectPath)
	}

	wg.Wait()
	close(resCh)
	for delRes := range resCh {
		res[delRes.object] = delRes.err
	}

	return res
}

// HasObjects checks whether the GCP bucket contains any objects that match the specified bucketPrefix.
func (r *OffloadingStorageGcpClient) HasObjects(ctx context.Context, bucketPrefix string) (bool, error) {
	q := gs.Query{Prefix: bucketPrefix + "/", Delimiter: "/"}
	it := r.bucketClient.Objects(ctx, &q)

	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("list object on GCP bucket: %w", err)
		}

		// Exclude the bucketPrefix "folder" itself
		if attrs != nil && attrs.Name == bucketPrefix+"/" {
			continue
		}

		return true, nil
	}
}

// List lists all objects that match the specified bucketPrefix.
func (r *OffloadingStorageGcpClient) List(ctx context.Context, bucketPrefix string) ([]string, error) {
	q := gs.Query{Prefix: bucketPrefix + "/", Delimiter: "/"}
	it := r.bucketClient.Objects(ctx, &q)
	objects := make([]string, 0)
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return objects, nil
		}

		if err != nil {
			return []string{}, fmt.Errorf("list object on GCP bucket: %w", err)
		}

		// Exclude the bucketPrefix "folder" itself
		if attrs != nil && attrs.Name == bucketPrefix+"/" {
			continue
		}

		objects = append(objects, filepath.Base(attrs.Name))
	}
}

// Download downloads a single object from the specified bucketPath to local path.
func (r *OffloadingStorageGcpClient) Download(ctx context.Context, bucketFullPath string, localFullPath string) error {
	// Use context timeouts to set an overall deadline for the operation, including all potential retries.
	// Having a cancelable context is critical here because the retry mechanism does not have a maximum
	// retry count and will continue retrying until the context is explicitly canceled.
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	file, err := os.Create(localFullPath)
	if err != nil {
		return fmt.Errorf("create file: %w", err)
	}

	o := r.bucketClient.Object(bucketFullPath).Retryer(
		// Use WithBackoff to control the timing of the exponential backoff.
		gs.WithBackoff(gax.Backoff{
			Max: 3 * time.Second,
		}),
		// We use preconditions when uploading objects to prevent race conditions.
		// This approach is categorized as "Conditionally idempotent" based on the guidelines at:
		// https://cloud.google.com/storage/docs/retry-strategy#idempotency-operations
		gs.WithPolicy(gs.RetryAlways),
	)

	rc, err := o.NewReader(ctx)
	if err != nil {
		return fmt.Errorf("create object reader: %w", err)
	}
	_, err = io.Copy(file, rc)
	if err != nil {
		return fmt.Errorf("copy local file to object writer: %w", err)
	}
	if err := rc.Close(); err != nil {
		return fmt.Errorf("close object reader: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close local file: %w", err)
	}
	return nil
}
