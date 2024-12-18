package offloading

import (
	"context"
	"errors"
	"fmt"
	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gocloud.dev/blob"
	"gocloud.dev/gcerrors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Test Upload
func TestSink_Upload(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		desc string

		// filesToUpload is a list of files to upload
		prefix string

		filesToUpload []string

		// filesOnLocal is a list of files actually on the local filesystem
		filesOnLocal       map[string]string
		expectedSuccessful map[string]string
		expectedErrored    map[string]error
	}{
		{
			desc:          "Upload objects",
			prefix:        "jerry" + testhelper.TempDir(t),
			filesToUpload: []string{"C-131", "C-137"},
			filesOnLocal: map[string]string{
				"C-131": "I am Mr. Frundles",
				"C-137": "Why are you here?",
			},
			expectedSuccessful: map[string]string{
				"C-131": "I am Mr. Frundles",
				"C-137": "Why are you here?",
			},
		},
		{
			desc:          "Upload objects but one is missing on local",
			prefix:        "jerry" + testhelper.TempDir(t),
			filesToUpload: []string{"C-131", "C-137", "5126"},
			filesOnLocal: map[string]string{
				"C-131": "I am Mr. Frundles",
				"C-137": "Why are you here?",
			},
			expectedSuccessful: map[string]string{
				"C-131": "I am Mr. Frundles",
				"C-137": "Why are you here?",
			},
			expectedErrored: map[string]error{
				"5126": os.ErrInvalid,
			},
		},
		{
			desc:          "prefix can be empty",
			prefix:        "",
			filesToUpload: []string{"C-131", "C-137", "5126"},
			filesOnLocal: map[string]string{
				"C-131": "I am Mr. Frundles",
				"C-137": "Why are you here?",
			},
			expectedSuccessful: map[string]string{
				"C-131": "I am Mr. Frundles",
				"C-137": "Why are you here?",
			},
			expectedErrored: map[string]error{
				"5126": os.ErrInvalid,
			},
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			ctx := testhelper.Context(t)
			sink := setupEmptyLocalBucket(t)
			defer closeBucket(t, sink)
			localDir := testhelper.TempDir(t)

			for k, v := range tc.filesOnLocal {
				err := os.WriteFile(filepath.Join(localDir, k), []byte(v), 0o666)
				require.NoError(t, err)
			}

			//prefix := "jerry" + testhelper.TempDir(t)
			for _, objectName := range tc.filesToUpload {
				err := sink.Upload(ctx, filepath.Join(localDir, objectName), tc.prefix)
				if err == nil {
					objKey := tc.prefix + "/" + objectName
					attr, err := sink.bucket.Attributes(ctx, objKey)
					require.NoError(t, err)
					require.Equal(t, attr.CacheControl, "no-store, no-transform")
					require.Equal(t, attr.ContentType, "application/octet-stream")

					var builder strings.Builder
					err = sink.bucket.Download(ctx, objKey, &builder, nil)
					require.NoError(t, err)
					require.Equal(t, tc.expectedSuccessful[objectName], builder.String())
				} else {
					require.True(t, errors.Is(err, tc.expectedErrored[objectName]))
					//require.Equal(t, tc.expectedErrored[objectName], err)
				}
			}

		})

	}

	t.Run("upload duplicated key whose writer finished later wins", func(t *testing.T) {
		ctx := testhelper.Context(t)
		localDirLoser := testhelper.TempDir(t)
		err := os.WriteFile(filepath.Join(localDirLoser, "i_am_key"), []byte("hello"), 0o666)
		require.NoError(t, err)
		localDirWinner := testhelper.TempDir(t)
		err = os.WriteFile(filepath.Join(localDirWinner, "i_am_key"), []byte("world"), 0o666)
		sink := setupEmptyLocalBucket(t)

		resCh := make(chan error, 2)
		go func() {
			time.Sleep(200 * time.Millisecond)
			resCh <- sink.Upload(ctx, filepath.Join(localDirLoser, "i_am_key"), "some/prefix")
		}()
		go func() {
			time.Sleep(300 * time.Millisecond)
			resCh <- sink.Upload(ctx, filepath.Join(localDirWinner, "i_am_key"), "some/prefix")
		}()

		<-resCh
		<-resCh

		var builder strings.Builder
		err = sink.bucket.Download(ctx, "some/prefix/i_am_key", &builder, nil)
		require.NoError(t, err)
		require.Equal(t, "world", builder.String())

	})

	t.Run("local file path cannot be empty", func(t *testing.T) {
		ctx := testhelper.Context(t)
		sink := setupEmptyLocalBucket(t)
		defer closeBucket(t, sink)

		err := sink.Upload(ctx, "", "some/prefix")
		require.Error(t, err)
	})

}

func TestSink_Upload_Timeout_Cancellation_And_Retry(t *testing.T) {
	t.Parallel()
	ctx := testhelper.Context(t)

	for _, tc := range []struct {
		desc           string
		maxRetry       uint
		overallTimeout time.Duration

		// operationTimeOut is the timer for each operation e.g. upload, download
		operationTimeOut time.Duration
		objectName       string
		simulationData   []Simulation
		expectedError    error
	}{
		{
			desc:             "upload failed with overall timer timeout no retry",
			maxRetry:         0,
			overallTimeout:   100 * time.Millisecond,
			operationTimeOut: 5 * time.Second,
			objectName:       "overall_timeout_obj_key",
			simulationData: []Simulation{
				{Delay: 10 * time.Second, Err: nil},
			},
			expectedError: SimulationErrorUploadCanceled,
		},
		{
			desc:             "upload success with some operation timeout and retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 100 * time.Millisecond,
			objectName:       "success_with_retry",
			simulationData: []Simulation{
				{300 * time.Millisecond, nil}, // this will timeout
				{300 * time.Millisecond, nil}, // this will timeout
				{10 * time.Millisecond, nil},  // this should succeed
			},
			expectedError: nil,
		},
		{
			desc:             "upload failed with operation timer timeout and with retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 50 * time.Millisecond,
			objectName:       "failed_even_retry",
			simulationData: []Simulation{
				{1 * time.Second, nil},
				{1 * time.Second, nil},
				{1 * time.Second, nil},
			},
			expectedError: SimulationErrorUploadCanceled,
		},
		{
			desc:             "upload success with simulated cancel and retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 10 * time.Second,
			objectName:       "success_with_cancel_and_retry",
			simulationData: []Simulation{
				{500 * time.Millisecond, SimulationErrorUploadCanceled},
				{500 * time.Millisecond, SimulationErrorUploadCanceled},
				{500 * time.Millisecond, nil},
			},
			expectedError: nil,
		},
		{
			desc:             "upload failed with simulated cancel and retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 10 * time.Second,
			objectName:       "success_with_cancel_and_retry",
			simulationData: []Simulation{
				{500 * time.Millisecond, SimulationErrorUploadCanceled},
				{500 * time.Millisecond, SimulationErrorUploadCanceled},
				{500 * time.Millisecond, SimulationErrorUploadCanceled},
			},
			expectedError: SimulationErrorUploadCanceled,
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			prefix := "some/prefix"
			localBucket := testhelper.TempDir(t)
			localBucketUri := fmt.Sprintf("file://%s", localBucket)
			bucket, err := blob.OpenBucket(ctx, localBucketUri)
			require.NoError(t, err)

			objectKey := fmt.Sprintf("%s/%s", prefix, tc.objectName)
			simulation := map[string][]Simulation{
				objectKey: tc.simulationData,
			}
			simuBucket, err := NewSimulationBucket(bucket, true, simulation)
			require.NoError(t, err)

			sink, err := NewSink(ctx, simuBucket, tc.overallTimeout, tc.maxRetry, tc.operationTimeOut)
			require.NoError(t, err)
			defer closeBucket(t, sink)

			localDir := testhelper.TempDir(t)
			err = os.WriteFile(filepath.Join(localDir, tc.objectName), []byte("Go long!"), 0o666)
			require.NoError(t, err)
			err = sink.Upload(ctx, filepath.Join(localDir, tc.objectName), prefix)
			if tc.expectedError != nil {
				require.ErrorIs(t, err, SimulationErrorUploadCanceled)
			} else {
				require.NoError(t, err)
			}

		})
	}

	t.Run("upload failed with overall cancel triggered no retry", func(t *testing.T) {
		prefix := "some/prefix"
		objectName := "overall_cancel_called"
		localBucket := testhelper.TempDir(t)
		localBucketUri := fmt.Sprintf("file://%s", localBucket)
		bucket, err := blob.OpenBucket(ctx, localBucketUri)
		objectKey := fmt.Sprintf("%s/%s", prefix, objectName)
		simulation := map[string][]Simulation{
			objectKey: {
				{1 * time.Second, nil},
			},
		}
		simuBucket, err := NewSimulationBucket(bucket, true, simulation)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(ctx)

		// the overall timer and operation timer are long enough
		sink, err := NewSink(ctx, simuBucket, 100*time.Second, 0, 10*time.Second)
		require.NoError(t, err)
		defer closeBucket(t, sink)

		localDir := testhelper.TempDir(t)
		err = os.WriteFile(filepath.Join(localDir, objectName), []byte("Go long!"), 0o666)
		require.NoError(t, err)
		errCh := make(chan error)
		go func() {
			errCh <- sink.Upload(ctx, filepath.Join(localDir, objectName), prefix)
		}()

		// trigger cancel
		cancel()
		err = <-errCh
		require.ErrorIs(t, err, SimulationErrorUploadCanceled)
	})

}

// Test Download
func TestSink_Download(t *testing.T) {
	ctx := testhelper.Context(t)
	for _, tc := range []struct {
		desc             string
		queryPrefix      string
		queryObjectNames []string
		expectedContent  map[string]string
		expectedError    map[string]gcerrors.ErrorCode
	}{
		{
			desc:             "download all objects",
			queryPrefix:      "jerry",
			queryObjectNames: []string{"C-131", "C-137"},
			expectedContent: map[string]string{
				"C-131": "I am Mr. Frundles",
				"C-137": "Why are you here?",
			},
		},
		{
			desc:             "Download nonexistent objects",
			queryPrefix:      "jerry",
			queryObjectNames: []string{"5126"},
			expectedContent:  map[string]string{},
			expectedError: map[string]gcerrors.ErrorCode{
				"5126": gcerrors.NotFound,
			},
		},
		{
			desc:             "Download nonexistent folder",
			queryPrefix:      "nonexistent",
			queryObjectNames: []string{"C-131"},
			expectedContent:  map[string]string{},
			expectedError: map[string]gcerrors.ErrorCode{
				"C-131": gcerrors.NotFound,
			},
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			var sink *Sink

			prefix := "jerry"
			objects := []fileBucketData{
				{
					ObjectName: "C-131",
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
				{
					ObjectName: "C-137",
					Content:    "Why are you here?",
					WriterOpt: blob.WriterOptions{
						ContentType:  "atext/html; charset=utf-8",
						CacheControl: "no-store, no-transform",
					},
				},
			}
			sink, _ = setupLocalBucket(t, prefix, objects)
			defer closeBucket(t, sink)
			localDir := testhelper.TempDir(t)

			for _, obj := range tc.queryObjectNames {
				objectKey := fmt.Sprintf("%s/%s", tc.queryPrefix, obj)
				localFullPath := filepath.Join(localDir, obj)
				err := sink.Download(ctx, objectKey, localFullPath)
				if err == nil {
					buf, err := os.ReadFile(localFullPath)
					require.NoError(t, err)
					require.Equal(t, tc.expectedContent[obj], string(buf))
				} else {
					require.Equal(t, tc.expectedError[obj], gcerrors.Code(err))
				}
			}

		})
	}
}

func TestSink_Download_Timeout_Cancellation_And_Retry(t *testing.T) {
	t.Parallel()
	ctx := testhelper.Context(t)

	for _, tc := range []struct {
		desc           string
		maxRetry       uint
		overallTimeout time.Duration

		// operationTimeOut is the timer for each operation e.g. upload, download
		operationTimeOut time.Duration
		objectName       string
		objectContent    string
		simulationData   []Simulation
		expectedError    error
	}{
		{
			desc:             "download failed with overall timer timeout no retry",
			maxRetry:         0,
			overallTimeout:   100 * time.Millisecond,
			operationTimeOut: 5 * time.Second,
			objectName:       "overall_timeout_obj_key",
			objectContent:    "it's about time",
			simulationData: []Simulation{
				{Delay: 10 * time.Second, Err: nil},
			},
			expectedError: SimulationErrorDownloadCanceled,
		},
		{
			desc:             "down success with some timeouts and retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 100 * time.Millisecond,
			objectName:       "success_with_retry",
			objectContent:    "with some network jitter, we made it",
			simulationData: []Simulation{
				{300 * time.Millisecond, nil}, // this will timeout
				{300 * time.Millisecond, nil}, // this will timeout
				{10 * time.Millisecond, nil},  // this should succeed
			},
			expectedError: nil,
		},
		{
			desc:             "download failed with operation timeout and with retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 50 * time.Millisecond,
			objectName:       "failed_even_retry",
			objectContent:    "we had a terrible network",
			simulationData: []Simulation{
				{1 * time.Second, nil},
				{1 * time.Second, nil},
				{1 * time.Second, nil},
			},
			expectedError: SimulationErrorDownloadCanceled,
		},
		{
			desc:             "down success with simulated cancel and retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 10 * time.Second,
			objectName:       "success_with_cancel_and_retry",
			simulationData: []Simulation{
				{500 * time.Millisecond, SimulationErrorDownloadCanceled},
				{500 * time.Millisecond, SimulationErrorDownloadCanceled},
				{500 * time.Millisecond, nil},
			},
			expectedError: nil,
		},
		{
			desc:             "download failed with simulated cancel and retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 10 * time.Second,
			objectName:       "success_with_cancel_and_retry",
			simulationData: []Simulation{
				{500 * time.Millisecond, SimulationErrorDownloadCanceled},
				{500 * time.Millisecond, SimulationErrorDownloadCanceled},
				{500 * time.Millisecond, SimulationErrorDownloadCanceled},
			},
			expectedError: SimulationErrorDownloadCanceled,
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			prefix := "some/prefix"
			objects := []fileBucketData{
				{
					ObjectName: tc.objectName,
					Content:    tc.objectContent,
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
			}
			_, bucket := setupLocalBucket(t, prefix, objects)

			objectKey := fmt.Sprintf("%s/%s", prefix, tc.objectName)
			simulation := map[string][]Simulation{
				objectKey: tc.simulationData,
			}
			simuBucket, err := NewSimulationBucket(bucket, true, simulation)
			require.NoError(t, err)
			sink, err := NewSink(ctx, simuBucket, tc.overallTimeout, tc.maxRetry, tc.operationTimeOut)
			require.NoError(t, err)
			defer closeBucket(t, sink)

			localDir := testhelper.TempDir(t)
			localFullPath := filepath.Join(localDir, tc.objectName)
			err = sink.Download(ctx, objectKey, localFullPath)

			if tc.expectedError != nil {
				require.ErrorIs(t, err, tc.expectedError)
			} else {
				buf, err := os.ReadFile(localFullPath)
				require.NoError(t, err)
				require.Equal(t, tc.objectContent, string(buf))
			}
		})
	}

	t.Run("download failed with overall cancel triggered no retry", func(t *testing.T) {
		prefix := "some/prefix"
		objectName := "overall_cancel_called"
		objectContent := "I can't wait forever"
		objects := []fileBucketData{
			{
				ObjectName: objectName,
				Content:    objectContent,
				WriterOpt: blob.WriterOptions{
					ContentType:  "application/octet-stream",
					CacheControl: "no-store, no-transform",
				},
			},
		}
		_, bucket := setupLocalBucket(t, prefix, objects)

		objectKey := fmt.Sprintf("%s/%s", prefix, objectName)
		simulation := map[string][]Simulation{
			objectKey: {
				{1 * time.Second, nil},
			},
		}
		simuBucket, err := NewSimulationBucket(bucket, true, simulation)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(ctx)
		sink, err := NewSink(ctx, simuBucket, 100*time.Second, 0, 10*time.Second)
		require.NoError(t, err)
		defer closeBucket(t, sink)

		localDir := testhelper.TempDir(t)
		localFullPath := filepath.Join(localDir, objectName)
		errCh := make(chan error)
		go func() {
			errCh <- sink.Download(ctx, objectKey, localFullPath)
		}()

		// trigger cancel
		cancel()
		err = <-errCh
		require.ErrorIs(t, err, SimulationErrorDownloadCanceled)
	})
}

func TestSink_Delete(t *testing.T) {
	ctx := testhelper.Context(t)

	for _, tc := range []struct {
		desc            string
		queryingPrefix  string
		createBucket    bool
		bucket          string
		prefix          string
		objects         []fileBucketData
		objectsToDelete []string
		objectsLeft     []string
		expectedRes     map[string]gcerrors.ErrorCode
	}{
		{
			desc:           "delete all objects",
			queryingPrefix: "jerry",
			prefix:         "jerry",
			objects: []fileBucketData{
				{
					ObjectName: "C-131",
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
				{
					ObjectName: "C-137",
					Content:    "Why are you here?",
					WriterOpt: blob.WriterOptions{
						ContentType:  "atext/html; charset=utf-8",
						CacheControl: "no-store, no-transform",
					},
				},
			},
			objectsToDelete: []string{"C-131", "C-137"},
			expectedRes:     map[string]gcerrors.ErrorCode{},
		},
		{
			desc:           "delete some objects",
			queryingPrefix: "jerry",
			prefix:         "jerry",
			objects: []fileBucketData{
				{
					ObjectName: "C-131",
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
				{
					ObjectName: "C-137",
					Content:    "Why are you here?",
					WriterOpt: blob.WriterOptions{
						ContentType:  "atext/html; charset=utf-8",
						CacheControl: "no-store, no-transform",
					},
				},
			},
			objectsToDelete: []string{"C-131"},
			objectsLeft:     []string{"C-137"},
			expectedRes:     map[string]gcerrors.ErrorCode{},
		},
		{
			desc:           "delete more objects than you have",
			queryingPrefix: "jerry",
			prefix:         "jerry",
			objects: []fileBucketData{
				{
					ObjectName: "C-131",
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
				{
					ObjectName: "C-137",
					Content:    "Why are you here?",
					WriterOpt: blob.WriterOptions{
						ContentType:  "atext/html; charset=utf-8",
						CacheControl: "no-store, no-transform",
					},
				},
			},
			objectsToDelete: []string{"C-131", "C-137", "5126"},
			objectsLeft:     []string{},
			expectedRes: map[string]gcerrors.ErrorCode{
				"jerry/5126": gcerrors.NotFound,
			},
		},
		{
			desc:           "delete nonexistent prefix",
			queryingPrefix: "nonexistent",
			prefix:         "jerry",
			objects: []fileBucketData{
				{
					ObjectName: "C-131",
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
			},
			objectsToDelete: []string{"C-131"},
			objectsLeft:     []string{"C-131"},
			expectedRes: map[string]gcerrors.ErrorCode{
				"nonexistent/C-131": gcerrors.NotFound,
			},
		},
		{
			desc:            "empty bucket",
			queryingPrefix:  "i-am-empty",
			prefix:          "i-am-empty",
			objects:         []fileBucketData{},
			objectsToDelete: []string{"C-131"},
			objectsLeft:     []string{},
			expectedRes: map[string]gcerrors.ErrorCode{
				"i-am-empty/C-131": gcerrors.NotFound,
			},
		},
		{
			desc:           "delete parameter is empty",
			queryingPrefix: "jerry",
			prefix:         "jerry",
			objects: []fileBucketData{
				{
					ObjectName: "C-131",
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
				{
					ObjectName: "C-137",
					Content:    "Why are you here?",
					WriterOpt: blob.WriterOptions{
						ContentType:  "atext/html; charset=utf-8",
						CacheControl: "no-store, no-transform",
					},
				},
			},
			objectsToDelete: []string{},
			expectedRes:     map[string]gcerrors.ErrorCode{},
			objectsLeft:     []string{"C-131", "C-137"},
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			var sink *Sink

			sink, _ = setupLocalBucket(t, tc.prefix, tc.objects)
			defer closeBucket(t, sink)

			actualResWithErrorCode := make(map[string]gcerrors.ErrorCode)
			res := sink.DeleteObjects(ctx, tc.queryingPrefix, tc.objectsToDelete)
			fmt.Println(res)
			for k, v := range res {
				actualResWithErrorCode[k] = gcerrors.Code(v)
			}
			require.Equal(t, tc.expectedRes, actualResWithErrorCode)

			actualObjectsLeft, err := sink.List(ctx, tc.prefix)
			require.NoError(t, err)
			require.ElementsMatch(t, tc.objectsLeft, actualObjectsLeft)
		})
	}
}

func TestSink_Delete_Timeout_Cancellation_And_Retry(t *testing.T) {

	t.Parallel()
	ctx := testhelper.Context(t)

	for _, tc := range []struct {
		desc           string
		maxRetry       uint
		overallTimeout time.Duration

		// operationTimeOut is the timer for each operation e.g. upload, download
		operationTimeOut time.Duration
		objectName       string
		simulationData   []Simulation
		expectedError    error
	}{
		{
			desc:             "delete failed with overall timer timeout no retry",
			maxRetry:         0,
			overallTimeout:   100 * time.Millisecond,
			operationTimeOut: 5 * time.Second,
			objectName:       "overall_timeout_obj_key",
			simulationData: []Simulation{
				{Delay: 10 * time.Second, Err: nil},
			},
			expectedError: SimulationErrorDeleteCanceled,
		},
		{
			desc:             "delete success with some timeouts and retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 100 * time.Millisecond,
			objectName:       "success_with_retry",
			simulationData: []Simulation{
				{300 * time.Millisecond, nil}, // this will timeout
				{300 * time.Millisecond, nil}, // this will timeout
				{10 * time.Millisecond, nil},  // this should succeed
			},
			expectedError: nil,
		},
		{
			desc:             "delete failed with operation timeout and with retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 50 * time.Millisecond,
			objectName:       "failed_even_retry",
			simulationData: []Simulation{
				{1 * time.Second, nil},
				{1 * time.Second, nil},
				{1 * time.Second, nil},
			},
			expectedError: SimulationErrorDeleteCanceled,
		},
		{
			desc:             "delete success with simulated cancel and retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 10 * time.Second,
			objectName:       "success_with_cancel_and_retry",
			simulationData: []Simulation{
				{500 * time.Millisecond, SimulationErrorDownloadCanceled},
				{500 * time.Millisecond, SimulationErrorDownloadCanceled},
				{500 * time.Millisecond, nil},
			},
			expectedError: nil,
		},
		{
			desc:             "delete failed with simulated cancel and retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 10 * time.Second,
			objectName:       "success_with_cancel_and_retry",
			simulationData: []Simulation{
				{500 * time.Millisecond, SimulationErrorDeleteCanceled},
				{500 * time.Millisecond, SimulationErrorDeleteCanceled},
				{500 * time.Millisecond, SimulationErrorDeleteCanceled},
			},
			expectedError: SimulationErrorDeleteCanceled,
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			prefix := "some/prefix"
			objects := []fileBucketData{
				{
					ObjectName: tc.objectName,
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
			}
			_, bucket := setupLocalBucket(t, prefix, objects)

			objectKey := fmt.Sprintf("%s/%s", prefix, tc.objectName)
			simulation := map[string][]Simulation{
				objectKey: tc.simulationData,
			}
			simuBucket, err := NewSimulationBucket(bucket, true, simulation)
			require.NoError(t, err)
			sink, err := NewSink(ctx, simuBucket, tc.overallTimeout, tc.maxRetry, tc.operationTimeOut)
			require.NoError(t, err)
			defer closeBucket(t, sink)

			res := sink.DeleteObjects(ctx, prefix, []string{objectKey})

			if tc.expectedError != nil {
				require.ErrorIs(t, res[objectKey], tc.expectedError)
			} else {
				require.NoError(t, res[objectKey])
				actualObjectsLeft, err := sink.List(ctx, prefix)
				require.NoError(t, err)
				require.Empty(t, actualObjectsLeft)
			}
		})
	}

	t.Run("download failed with overall cancel triggered no retry", func(t *testing.T) {
		prefix := "some/prefix"
		objectName := "overall_cancel_called"
		objectContent := "I can't wait forever"
		objects := []fileBucketData{
			{
				ObjectName: objectName,
				Content:    objectContent,
				WriterOpt: blob.WriterOptions{
					ContentType:  "application/octet-stream",
					CacheControl: "no-store, no-transform",
				},
			},
		}
		_, bucket := setupLocalBucket(t, prefix, objects)

		objectKey := fmt.Sprintf("%s/%s", prefix, objectName)
		simulation := map[string][]Simulation{
			objectKey: {
				{1 * time.Second, nil},
			},
		}
		simuBucket, err := NewSimulationBucket(bucket, true, simulation)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(ctx)
		sink, err := NewSink(ctx, simuBucket, 100*time.Second, 0, 10*time.Second)
		require.NoError(t, err)
		defer closeBucket(t, sink)

		errCh := make(chan map[string]error)
		go func() {
			errCh <- sink.DeleteObjects(ctx, prefix, []string{objectKey})
		}()

		// trigger cancel
		cancel()
		res := <-errCh
		require.ErrorIs(t, res[objectKey], SimulationErrorDeleteCanceled)
	})
}

// Test List
func TestSink_List(t *testing.T) {
	ctx := testhelper.Context(t)

	for _, tc := range []struct {
		desc           string
		queryingPrefix string
		createBucket   bool
		bucket         string
		prefix         string
		objects        []fileBucketData
		expectedRes    []string
		expectedErr    error
	}{
		{
			desc:           "bucket with objects",
			queryingPrefix: "jerry",
			prefix:         "jerry",
			objects: []fileBucketData{
				{
					ObjectName: "C-131",
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
				{
					ObjectName: "C-137",
					Content:    "Why are you here?",
					WriterOpt: blob.WriterOptions{
						ContentType:  "atext/html; charset=utf-8",
						CacheControl: "no-store, no-transform",
					},
				},
			},
			expectedRes: []string{"C-131", "C-137"},
			expectedErr: nil,
		},
		{
			desc:           "prefix with / ending",
			queryingPrefix: "jerry/",
			prefix:         "jerry",
			objects: []fileBucketData{
				{
					ObjectName: "C-131",
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
			},
			expectedRes: []string{},
			expectedErr: nil,
		},
		{
			desc:           "nonexistent prefix in a bucket with objects",
			queryingPrefix: "nonexistent",
			prefix:         "jerry",
			objects: []fileBucketData{
				{
					ObjectName: "C-131",
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
			},
			expectedRes: []string{},
			expectedErr: nil,
		},
		{
			desc:           "empty bucket",
			queryingPrefix: "i-am-empty",
			prefix:         "i-am-empty",
			objects:        []fileBucketData{},
			expectedRes:    []string{},
			expectedErr:    nil,
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			var sink *Sink

			sink, _ = setupLocalBucket(t, tc.prefix, tc.objects)
			defer closeBucket(t, sink)

			res, err := sink.List(ctx, tc.queryingPrefix)
			require.NoError(t, err)

			require.Equal(t, tc.expectedRes, res)
		})
	}
	//sink := setupLocalBucket(t)
	//defer closeBucket(t, sink)
	//
	//res, err := sink.List(ctx, "jerryboree")
	//require.NoError(t, err)
	//require.ElementsMatch(t, res, []string{"C-137", "C-131"})
}

func TestSink_List_Timeout_Cancellation_And_Retry(t *testing.T) {
	t.Parallel()
	ctx := testhelper.Context(t)

	for _, tc := range []struct {
		desc           string
		maxRetry       uint
		overallTimeout time.Duration

		// operationTimeOut is the timer for each operation e.g. upload, download
		operationTimeOut time.Duration
		objectName       string
		simulationData   []Simulation
		expectedError    error
	}{
		{
			desc:             "list failed with overall timer timeout no retry",
			maxRetry:         0,
			overallTimeout:   100 * time.Millisecond,
			operationTimeOut: 5 * time.Second,
			objectName:       "overall_timeout_obj_key",
			simulationData: []Simulation{
				{Delay: 10 * time.Second, Err: nil},
			},
			expectedError: SimulationErrorListCanceled,
		},
		{
			desc:             "list success with some timeouts and retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 100 * time.Millisecond,
			objectName:       "success_with_retry",
			simulationData: []Simulation{
				{300 * time.Millisecond, nil}, // this will timeout
				{300 * time.Millisecond, nil}, // this will timeout
				{10 * time.Millisecond, nil},  // this should succeed
			},
			expectedError: nil,
		},
		{
			desc:             "list failed with operation timeout and with retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 50 * time.Millisecond,
			objectName:       "failed_even_retry",
			simulationData: []Simulation{
				{1 * time.Second, nil},
				{1 * time.Second, nil},
				{1 * time.Second, nil},
			},
			expectedError: SimulationErrorListCanceled,
		},
		{
			desc:             "list success with simulated cancel and retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 10 * time.Second,
			objectName:       "success_with_cancel_and_retry",
			simulationData: []Simulation{
				{500 * time.Millisecond, SimulationErrorDownloadCanceled},
				{500 * time.Millisecond, SimulationErrorDownloadCanceled},
				{500 * time.Millisecond, nil},
			},
			expectedError: nil,
		},
		{
			desc:             "delete failed with simulated cancel and retry",
			maxRetry:         2,
			overallTimeout:   60 * time.Second,
			operationTimeOut: 10 * time.Second,
			objectName:       "success_with_cancel_and_retry",
			simulationData: []Simulation{
				{500 * time.Millisecond, SimulationErrorDeleteCanceled},
				{500 * time.Millisecond, SimulationErrorDeleteCanceled},
				{500 * time.Millisecond, SimulationErrorDeleteCanceled},
			},
			expectedError: SimulationErrorDeleteCanceled,
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			prefix := "some/prefix"
			objects := []fileBucketData{
				{
					ObjectName: tc.objectName,
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
			}
			_, bucket := setupLocalBucket(t, prefix, objects)

			// When simulating listing, simulation data key is prefix + "/"
			// Since we pass prefix in List()
			// TODO why
			//simulationKey := fmt.Sprintf("%s/", prefix)
			objectKey := fmt.Sprintf("%s/%s", prefix, tc.objectName)
			simulation := map[string][]Simulation{
				objectKey: tc.simulationData,
			}
			simuBucket, err := NewSimulationBucket(bucket, true, simulation)
			require.NoError(t, err)

			simuBucketPtr, ok := simuBucket.(*SimulationBucket)
			require.True(t, ok)

			sink, err := NewSink(ctx, simuBucket, tc.overallTimeout, tc.maxRetry, tc.operationTimeOut)
			//simuBucketPtr.ListOperationCtx = sink.ctx

			require.NoError(t, err)
			defer closeBucket(t, sink)

			res, err := list(ctx, sink, prefix, simuBucketPtr.ListSimu)
			if tc.expectedError != nil {
				require.ErrorIs(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
				require.ElementsMatch(t, res, []string{tc.objectName})
			}

			//res := sink.DeleteObjects(ctx, prefix, []string{objectKey})

			//if tc.expectedError != nil {
			//	require.ErrorIs(t, res[objectKey], tc.expectedError)
			//} else {
			//	require.NoError(t, res[objectKey])
			//	actualObjectsLeft, err := sink.List(ctx, prefix)
			//	require.NoError(t, err)
			//	require.Empty(t, actualObjectsLeft)
			//}
		})
	}

	t.Run("list failed with overall cancel triggered no retry", func(t *testing.T) {
		prefix := "some/prefix"
		objectName := "overall_cancel_called"
		objectContent := "I can't wait forever"
		objects := []fileBucketData{
			{
				ObjectName: objectName,
				Content:    objectContent,
				WriterOpt: blob.WriterOptions{
					ContentType:  "application/octet-stream",
					CacheControl: "no-store, no-transform",
				},
			},
		}
		_, bucket := setupLocalBucket(t, prefix, objects)

		objectKey := fmt.Sprintf("%s/%s", prefix, objectName)
		simulation := map[string][]Simulation{
			objectKey: {
				{1 * time.Second, nil},
			},
		}
		simuBucket, err := NewSimulationBucket(bucket, true, simulation)
		require.NoError(t, err)

		simuBucketPtr, ok := simuBucket.(*SimulationBucket)
		require.True(t, ok)

		ctx, cancel := context.WithCancel(ctx)
		sink, err := NewSink(ctx, simuBucket, 100*time.Second, 0, 10*time.Second)
		require.NoError(t, err)
		defer closeBucket(t, sink)

		errCh := make(chan error)
		go func() {
			_, err := list(ctx, sink, prefix, simuBucketPtr.ListSimu)
			errCh <- err
		}()

		// trigger cancel
		cancel()
		res := <-errCh
		require.ErrorIs(t, res, SimulationErrorListCanceled)
	})
}

func TestSink_HasObjects(t *testing.T) {
	ctx := testhelper.Context(t)

	for _, tc := range []struct {
		desc           string
		queryingPrefix string
		createBucket   bool
		bucket         string
		prefix         string
		objects        []fileBucketData
		expectedRes    bool
		expectedErr    error
	}{
		{
			desc:           "bucket with objects",
			queryingPrefix: "jerry",
			prefix:         "jerry",
			objects: []fileBucketData{
				{
					ObjectName: "C-131",
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
				{
					ObjectName: "C-137",
					Content:    "Why are you here?",
					WriterOpt: blob.WriterOptions{
						ContentType:  "atext/html; charset=utf-8",
						CacheControl: "no-store, no-transform",
					},
				},
			},
			expectedRes: true,
			expectedErr: nil,
		},
		{
			desc:           "prefix with / ending",
			queryingPrefix: "jerry/",
			prefix:         "jerry",
			objects: []fileBucketData{
				{
					ObjectName: "C-131",
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
			},
			expectedRes: false,
			expectedErr: nil,
		},
		{
			desc:           "nonexistent prefix in a bucket with objects",
			queryingPrefix: "nonexistent",
			prefix:         "jerry",
			objects: []fileBucketData{
				{
					ObjectName: "C-131",
					Content:    "I am Mr. Frundles",
					WriterOpt: blob.WriterOptions{
						ContentType:  "application/octet-stream",
						CacheControl: "no-store, no-transform",
					},
				},
			},
			expectedRes: false,
			expectedErr: nil,
		},
		{
			desc:           "empty bucket",
			queryingPrefix: "i-am-empty",
			prefix:         "i-am-empty",
			objects:        []fileBucketData{},
			expectedRes:    false,
			expectedErr:    nil,
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			var sink *Sink

			sink, _ = setupLocalBucket(t, tc.prefix, tc.objects)
			defer closeBucket(t, sink)

			res, err := sink.HasObjects(ctx, tc.queryingPrefix)
			require.NoError(t, err)
			require.Equal(t, tc.expectedRes, res)
		})
	}
}

// Setup Bucket based on local file system
func setupEmptyLocalBucket(t *testing.T) *Sink {
	ctx := testhelper.Context(t)
	localBucket := testhelper.TempDir(t)
	localBucketUri := fmt.Sprintf("file://%s", localBucket)
	bucket, err := blob.OpenBucket(ctx, localBucketUri)
	require.NoError(t, err)
	sink, err := NewSink(ctx, bucket, 60*time.Second, 1, 3*time.Second)
	require.NoError(t, err)
	return sink
}

// Add file to bucket
type fileBucketData struct {
	ObjectName string
	Content    string
	WriterOpt  blob.WriterOptions
}

func setupLocalBucket(t *testing.T, prefix string, objectsToUpload []fileBucketData) (*Sink, *blob.Bucket) {

	ctx := testhelper.Context(t)
	bucket := testhelper.TempDir(t)
	localBucketUri := fmt.Sprintf("file://%s", bucket)
	localBucket, err := blob.OpenBucket(ctx, localBucketUri)
	require.NoError(t, err)
	sink, err := NewSink(ctx, localBucket, 60*time.Second, 1, 3*time.Second)
	require.NoError(t, err)

	for _, obj := range objectsToUpload {
		objectKey := filepath.Join(prefix, obj.ObjectName)
		content := strings.NewReader(obj.Content)
		require.NoError(t, err)
		err = sink.bucket.Upload(ctx, objectKey, content, &obj.WriterOpt)
		require.NoError(t, err)
	}

	return sink, localBucket
}

// Clean up bucket ??
func closeBucket(t *testing.T, sink *Sink) {
	err := sink.bucket.Close()
	require.NoError(t, err)
}
