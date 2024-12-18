package offloading

import (
	"context"
	"errors"
	"fmt"
	"gitlab.com/gitlab-org/gitaly/v16/internal/backoff"
	"gocloud.dev/blob"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "gocloud.dev/blob/azureblob" // register Azure driver
	_ "gocloud.dev/blob/fileblob"  // register file driver
	_ "gocloud.dev/blob/gcsblob"   // register Google Cloud driver
	_ "gocloud.dev/blob/memblob"   // register in-memory driver
	_ "gocloud.dev/blob/s3blob"
)

type Bucket interface {
	Download(ctx context.Context, key string, w io.Writer, opts *blob.ReaderOptions) error
	Upload(ctx context.Context, key string, r io.Reader, opts *blob.WriterOptions) error
	List(opts *blob.ListOptions) *blob.ListIterator
	Delete(ctx context.Context, key string) (err error)
	Attributes(ctx context.Context, key string) (*blob.Attributes, error)
	Close() error
}

type Iterator interface {
	Next(ctx context.Context) (*blob.ListObject, error)
}

// Sink is a wrapper around the storage bucket used for uploading/downloading packfiles
type Sink struct {
	ctx          context.Context
	globalCancel context.CancelFunc
	//sink    *backup.Sink
	timeout time.Duration
	bucket  Bucket
	retry   backoff.Strategy

	// maxRetry is 0 mean no retry
	maxRetry     uint
	retryTimeout time.Duration
}

// NewSink creates a Sink from the given parameters.
func NewSink(ctx context.Context, bucket Bucket, timeout time.Duration, maxRetry uint, retryTimeout time.Duration) (*Sink, error) {
	//sink, err := backup.ResolveSink(ctx, uri)
	//bucket, err := blob.OpenBucket(ctx, uri)
	//if err != nil {
	//	return nil, fmt.Errorf("open bucket: %w", err)
	//}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	return &Sink{
		ctx:          ctx,
		globalCancel: cancel,
		timeout:      timeout,
		bucket:       bucket,
		retry:        backoff.NewDefaultExponential(rand.New(rand.NewSource(time.Now().UnixNano()))),
		maxRetry:     maxRetry,
		retryTimeout: retryTimeout,
	}, nil
}

// TODO upload just upload one single file to the bucket
func (r *Sink) Upload(ctx context.Context, fullFilePath string, prefix string) (returnErr error) {
	// Use context timeouts to set an overall deadline for the operation, including all potential retries.
	// Having a cancelable context is critical here because the retry mechanism does not have a maximum
	// retry count and will continue retrying until the context is explicitly canceled.
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	//var cancel context.CancelFunc
	defer cancel()

	file, err := os.Open(fullFilePath)
	defer func() {
		if err := file.Close(); err != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("close local file writer: %w", err))
		}
	}()
	if err != nil {
		return fmt.Errorf("open file: %w", err)
	}

	objectKey := fmt.Sprintf("%s/%s", prefix, filepath.Base(fullFilePath))
	for retry := uint(0); retry <= r.maxRetry; {
		operationCtx, operationCancel := context.WithTimeout(ctx, r.retryTimeout)
		err = r.bucket.Upload(operationCtx, objectKey, file, &blob.WriterOptions{
			// 'no-store' - we don't want the backup to be cached as the content could be changed,
			// so we always want a fresh and up to date data
			// https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Cache-Control#cacheability
			// 'no-transform' - disallows intermediates to modify data
			// https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Cache-Control#other
			CacheControl: "no-store, no-transform",
			ContentType:  "application/octet-stream",
			ContentMD5:   make([]byte, 0),
		})
		operationCancel()
		if err == nil || r.maxRetry == 0 {
			break
		} else {
			timer := time.NewTimer(r.retry.Backoff(retry))
			select {
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf("uoload object cancelled %q: %w", objectKey, err)
			case <-timer.C:
				// Refresh timer expires, issue another try.
				retry++
			}
		}
	}
	if err != nil {
		return fmt.Errorf("upload object %q: %w", objectKey, err)
	}
	return nil
}

// download
func (r *Sink) Download(ctx context.Context, objectKey string, fullFilePath string) (returnErr error) {
	// Use context timeouts to set an overall deadline for the operation, including all potential retries.
	// Having a cancelable context is critical here because the retry mechanism does not have a maximum
	// retry count and will continue retrying until the context is explicitly canceled.
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	file, err := os.Create(fullFilePath)
	defer func() {
		if err := file.Close(); err != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("close local file: %w", err))
		}
	}()
	if err != nil {
		return fmt.Errorf("create file: %w", err)
	}

	for retry := uint(0); retry <= r.maxRetry; {
		operationCtx, operationCancel := context.WithTimeout(ctx, r.retryTimeout)
		err = r.bucket.Download(operationCtx, objectKey, file, nil)
		operationCancel()
		if err == nil || r.maxRetry == 0 {
			break
		} else {
			timer := time.NewTimer(r.retry.Backoff(retry))
			select {
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf("download object cancelled %q: %w", objectKey, err)
			case <-timer.C:
				// Refresh timer expires, issue another try.
				retry++
			}
		}
	}
	if err != nil {
		return fmt.Errorf("download object: %w", err)
	}
	return nil
}

//// upload just upload one single file to the bucket
//func (r *Sink) upload(ctx context.Context, fullFilePath string, prefix string) (returnErr error) {
//	// Use context timeouts to set an overall deadline for the operation, including all potential retries.
//	// Having a cancelable context is critical here because the retry mechanism does not have a maximum
//	// retry count and will continue retrying until the context is explicitly canceled.
//	ctx, cancel := context.WithTimeout(ctx, r.timeout)
//	defer cancel()
//
//	file, err := os.Open(fullFilePath)
//	defer func() {
//		if err := file.Close(); err != nil {
//			returnErr = errors.Join(returnErr, fmt.Errorf("close local file writer: %w", err))
//		}
//	}()
//	if err != nil {
//		return fmt.Errorf("open file: %w", err)
//	}
//
//	objectKey := fmt.Sprintf("%s/%s", prefix, filepath.Base(fullFilePath))
//	wc, err := r.sink.GetWriter(ctx, objectKey)
//	defer func() {
//		if err := wc.Close(); err != nil {
//			returnErr = errors.Join(returnErr, fmt.Errorf("close object writer: %w", err))
//		}
//	}()
//	if err != nil {
//		return fmt.Errorf("get writer: %w", err)
//	}
//
//	_, err = io.Copy(wc, file)
//	if err != nil {
//		return fmt.Errorf("copy local file to object writer: %w", err)
//	}
//
//	return nil
//}
//
//// download
//func (r *Sink) download(ctx context.Context, objectKey string, fullFilePath string) (returnErr error) {
//	// Use context timeouts to set an overall deadline for the operation, including all potential retries.
//	// Having a cancelable context is critical here because the retry mechanism does not have a maximum
//	// retry count and will continue retrying until the context is explicitly canceled.
//	ctx, cancel := context.WithTimeout(ctx, r.timeout)
//	defer cancel()
//
//	file, err := os.Create(fullFilePath)
//	defer func() {
//		if err := file.Close(); err != nil {
//			returnErr = errors.Join(returnErr, fmt.Errorf("close local file: %w", err))
//		}
//	}()
//	if err != nil {
//		return fmt.Errorf("create file: %w", err)
//	}
//
//	// TODO hwo to do retry?
//	// TODO what is the option?
//	rc, err := r.sink.GetReader(ctx, objectKey)
//	defer func() {
//		if err := rc.Close(); err != nil {
//			returnErr = errors.Join(returnErr, fmt.Errorf("close obeject reader: %w", err))
//		}
//	}()
//	if err != nil {
//		return fmt.Errorf("get reader: %w", err)
//	}
//	_, err = io.Copy(file, rc)
//	if err != nil {
//		return fmt.Errorf("copy object reader to local file: %w", err)
//	}
//
//	return nil
//}

// List
func (r *Sink) List(ctx context.Context, prefix string) (res []string, err error) {

	return list(ctx, r, prefix, r.bucket.List)

	//ctx, cancel := context.WithTimeout(ctx, r.timeout)
	//defer cancel()
	//for retry := uint(0); retry <= r.maxRetry; {
	//
	//	res, err = list(ctx, r, prefix, r.bucket.List)
	//
	//	if err == nil || r.maxRetry == 0 {
	//		break
	//	} else {
	//		timer := time.NewTimer(r.retry.Backoff(retry))
	//		select {
	//		case <-ctx.Done():
	//			timer.Stop()
	//			return []string{}, fmt.Errorf("list object cancelled %w", err)
	//		case <-timer.C:
	//			// Refresh timer expires, issue another try.
	//			retry++
	//		}
	//	}
	//}
	//
	////listFunc :=
	////r.bucket.List(&blob.ListOptions{
	////			Prefix:    prefix + "/",
	////			Delimiter: "/",
	////		})
	//if err != nil {
	//	return []string{}, fmt.Errorf("list object %w", err)
	//
	//}
	//return res, nil
	//defer r.globalCancel()
	//for retry := uint(0); retry <= r.maxRetry; {
	//	operationCtx, operationCancel := context.WithTimeout(r.ctx, r.retryTimeout)
	//	it := r.bucket.List(&blob.ListOptions{
	//		Prefix:    prefix + "/",
	//		Delimiter: "/",
	//	})
	//	objects := make([]string, 0)
	//	for {
	//		var err error
	//		var attrs *blob.ListObject
	//		if it != nil {
	//			attrs, err = it.Next(operationCtx)
	//			if errors.Is(err, io.EOF) {
	//				operationCancel()
	//				return objects, nil
	//			}
	//		}
	//
	//		if it == nil || err != nil {
	//			if r.maxRetry == 0 {
	//				operationCancel()
	//				return []string{}, fmt.Errorf("list objects: %w", err)
	//			}
	//			timer := time.NewTimer(r.retry.Backoff(retry))
	//			select {
	//			case <-ctx.Done():
	//				timer.Stop()
	//				operationCancel()
	//				return []string{}, fmt.Errorf("download object cancelled: %w", err)
	//			case <-timer.C:
	//				// Refresh timer expires, issue another try.
	//				retry++
	//				break
	//			}
	//		}
	//
	//		// Exclude the bucketPrefix "folder" itself
	//		if attrs != nil && attrs.Key == prefix+"/" {
	//			continue
	//		}
	//		objects = append(objects, filepath.Base(attrs.Key))
	//	}
	//}
	//return []string{}, fmt.Errorf("list object enter iteration loop")
}

//type originalListFunc func(opts *blob.ListOptions) *blob.ListIterator
//type wrapperListFunc func(opts *blob.ListOptions) *ListIteratorWrapper

type ListFunc[T Iterator] func(opts *blob.ListOptions) T

func list[T Iterator](ctx context.Context, r *Sink, prefix string, listFunc ListFunc[T]) (res []string, err error) {
	//defer r.globalCancel()

	core := func() (res []string, err error) {
		var listErr error
		var attrs *blob.ListObject
		it := listFunc(&blob.ListOptions{
			Prefix:    prefix + "/",
			Delimiter: "/",
		})
		objects := make([]string, 0)
		for {
			operationCtx, operationCancel := context.WithTimeout(ctx, r.retryTimeout)
			attrs, listErr = it.Next(operationCtx)
			operationCancel()

			if errors.Is(listErr, io.EOF) {
				return objects, nil
			}

			if listErr != nil {
				return []string{}, fmt.Errorf("list object on GCP bucket: %w", listErr)
			}

			// Exclude the bucketPrefix "folder" itself
			if attrs != nil && attrs.Key == prefix+"/" {
				continue
			}

			objects = append(objects, filepath.Base(attrs.Key))
		}
	}

	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	for retry := uint(0); retry <= r.maxRetry; {

		res, err = core()

		if err == nil || r.maxRetry == 0 {
			break
		} else {
			timer := time.NewTimer(r.retry.Backoff(retry))
			select {
			case <-ctx.Done():
				timer.Stop()
				return []string{}, fmt.Errorf("list object cancelled %w", err)
			case <-timer.C:
				// Refresh timer expires, issue another try.
				retry++
			}
		}
	}

	if err != nil {
		return []string{}, fmt.Errorf("list object %w", err)

	}
	return res, nil

	//ctx, cancel := context.WithTimeout(ctx, r.timeout)
	//defer cancel()
	//for retry := uint(0); retry <= r.maxRetry; {
	//	//it := r.bucket.List(&blob.ListOptions{
	//	//	Prefix:    prefix + "/",
	//	//	Delimiter: "/",
	//	//})
	//	it := listFunc(&blob.ListOptions{
	//		Prefix:    prefix + "/",
	//		Delimiter: "/",
	//	})
	//	objects := make([]string, 0)
	//	for {
	//		var err error
	//		var attrs *blob.ListObject
	//
	//		operationCtx, operationCancel := context.WithTimeout(r.ctx, r.retryTimeout)
	//		attrs, err = it.Next(operationCtx)
	//		if errors.Is(err, io.EOF) {
	//			operationCancel()
	//			return objects, nil
	//		}
	//
	//		if err != nil {
	//			if r.maxRetry == 0 {
	//				operationCancel()
	//				return []string{}, fmt.Errorf("list objects: %w", err)
	//			}
	//			timer := time.NewTimer(r.retry.Backoff(retry))
	//			select {
	//			case <-ctx.Done():
	//				timer.Stop()
	//				operationCancel()
	//				return []string{}, fmt.Errorf("download object cancelled: %w", err)
	//			case <-timer.C:
	//				// Refresh timer expires, issue another try.
	//				retry++
	//				break
	//			}
	//		}
	//
	//		// Exclude the bucketPrefix "folder" itself
	//		if attrs != nil && attrs.Key == prefix+"/" {
	//			continue
	//		}
	//
	//		if attrs != nil {
	//			objects = append(objects, filepath.Base(attrs.Key))
	//		}
	//
	//	}
	//}
	//return []string{}, fmt.Errorf("list object enter iteration loop")
}

// HasObjects
func (r *Sink) HasObjects(ctx context.Context, prefix string) (bool, error) {
	it := r.bucket.List(&blob.ListOptions{
		Prefix:    prefix + "/",
		Delimiter: "/",
	})

	for {
		attrs, err := it.Next(ctx)
		if errors.Is(err, io.EOF) {
			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("list objects: %w", err)
		}

		// Exclude the bucketPrefix "folder" itself
		if attrs != nil && attrs.Key == prefix+"/" {
			continue
		}

		return true, nil
	}
}

//func (r *Sink) IsEmpty(ctx context.Context, prefix string) (bool, error) {
//	res, err := r.HasObjects(ctx, prefix)
//	if err != nil {
//		return false, err
//	}
//	return !res, nil
//}

// DeleteObjects attempts to delete given objects within the specified bucketPrefix.
// It employs a retry mechanism to ensure objects are deleted with best-effort.
// Result is objectKey map to error
func (r *Sink) DeleteObjects(ctx context.Context, prefix string, objectNames []string) map[string]error {
	res := make(map[string]error)
	if len(objectNames) == 0 {
		return res
	}

	// Use context timeouts to set an overall deadline for the operation, including all potential retries.
	// Having a cancelable context is critical here because the retry mechanism does not have a maximum
	// retry count and will continue retrying until the context is explicitly canceled.
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	wg := sync.WaitGroup{}
	type deleteResult struct {
		object string
		err    error
	}
	resCh := make(chan deleteResult, len(objectNames))

	// In the context of inactive repo offloading, the number of objects are expected to be small.
	// Therefore, we can afford to use a goroutine for each object.
	for _, object := range objectNames {
		wg.Add(1)
		objectPath := fmt.Sprintf("%s/%s", prefix, filepath.Base(object))
		go func(obj string) {
			defer wg.Done()
			var err error
			for retry := uint(0); retry <= r.maxRetry; {
				operationCtx, operationCancel := context.WithTimeout(ctx, r.retryTimeout)
				err = r.bucket.Delete(operationCtx, obj)
				operationCancel()
				if err == nil || r.maxRetry == 0 {
					break
				} else {
					timer := time.NewTimer(r.retry.Backoff(retry))
					select {
					case <-ctx.Done():
						timer.Stop()
						err = fmt.Errorf("delete object cancelled %q: %w", obj, err)
					case <-timer.C:
						// Refresh timer expires, issue another try.
						retry++
					}
				}
			}
			resCh <- deleteResult{object: obj, err: err}
		}(objectPath)
	}

	wg.Wait()
	close(resCh)
	for delRes := range resCh {
		if delRes.err != nil {
			res[delRes.object] = delRes.err
		}
	}

	return res
}
