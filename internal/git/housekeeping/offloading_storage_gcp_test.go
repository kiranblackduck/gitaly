package housekeeping

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	gs "cloud.google.com/go/storage"
	"github.com/fullstorydev/emulators/storage/gcsemu"
	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
)

func TestOffloadingStorageGcpClient_Upload(t *testing.T) {
	t.Parallel()
	ctx := testhelper.Context(t)

	client, svr := setupGcsEmulator(t, ctx)
	defer teardownGcsEmulator(t, client, svr)

	bucket := "test-bucket"
	offloadingClient := NewOffloadingStorageGcpClient(client, bucket)

	for _, tc := range []struct {
		desc string

		// filesToUpload is a list of files to upload
		filesToUpload []string

		// filesOnLocal is a list of files actually on the local filesystem
		filesOnLocal    []string
		expectedErrMsgs []string
	}{
		{
			desc:          "Upload objects",
			filesToUpload: []string{"obj1.txt", "obj2.txt", "obj3.txt"},
			filesOnLocal:  []string{"obj1.txt", "obj2.txt", "obj3.txt"},
			// expect no error
		},
		{
			desc:          "Upload objects but one is missing on local",
			filesToUpload: []string{"obj1.txt", "obj2.txt", "obj3.txt"},
			filesOnLocal:  []string{"obj1.txt", "obj2.txt"},
			expectedErrMsgs: []string{
				"",
				"",
				"open file: open %s/obj3.txt: no such file or directory",
			},
		},
		{
			desc:          "No object to upload",
			filesToUpload: []string{},
			filesOnLocal:  []string{},
			// expect no error
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			dir := testhelper.TempDir(t)

			prefix := "test-upload" + testhelper.TempDir(t)
			for _, f := range tc.filesOnLocal {
				err := os.WriteFile(filepath.Join(dir, f), []byte("hello world"), 0o666)
				require.NoError(t, err)
			}

			errCh := make(chan error)
			var wg sync.WaitGroup
			for _, f := range tc.filesToUpload {
				wg.Add(1)
				go func(file string) {
					defer wg.Done()
					errCh <- offloadingClient.Upload(ctx, filepath.Join(dir, file), prefix)
				}(f)
			}

			// Close the error channel once all goroutines are done
			go func() {
				wg.Wait()
				close(errCh) // Close the channel after all goroutines finish
			}()

			// Process errors from the channel
			var actualErrMsgs []string
			if len(tc.expectedErrMsgs) == 0 {
				for err := range errCh {
					require.NoError(t, err) // Handle any errors
				}
				// Validate uploaded files
				uploadedFiles, _ := offloadingClient.List(ctx, prefix)
				require.ElementsMatch(t, tc.filesToUpload, uploadedFiles)
			} else {

				// prepare error messages

				for i, f := range tc.expectedErrMsgs {
					if f != "" {
						tc.expectedErrMsgs[i] = fmt.Sprintf(f, dir)
					}
				}

				for err := range errCh {
					if err == nil {
						actualErrMsgs = append(actualErrMsgs, "")
					} else {
						actualErrMsgs = append(actualErrMsgs, err.Error())
					}
				}
				require.ElementsMatch(t, tc.expectedErrMsgs, actualErrMsgs)
			}
		})
	}
}

func TestOffloadingStorageGcpClient_Delete(t *testing.T) {
	t.Parallel()
	ctx := testhelper.Context(t)

	client, svr := setupGcsEmulator(t, ctx)
	defer teardownGcsEmulator(t, client, svr)

	bucket := "test-bucket"
	offloadingClient := NewOffloadingStorageGcpClient(client, bucket)

	t.Run("Delete objects", func(t *testing.T) {
		prefix := "test-delete" + testhelper.TempDir(t)

		filesToUpload := []string{"obj1.txt", "obj2.txt", "obj3.txt"}
		createObjectsInOffloadingStorage(t, ctx, offloadingClient, prefix, filesToUpload)

		offloadingClient.TryDelete(ctx, prefix, filesToUpload)

		// Validate uploaded files are deleted
		uploadedFiles, _ := offloadingClient.List(ctx, prefix)
		require.Empty(t, uploadedFiles)
	})

	t.Run("Delete empty list", func(t *testing.T) {
		prefix := "test-delete" + testhelper.TempDir(t)

		filesToUpload := []string{"obj1.txt", "obj2.txt", "obj3.txt"}
		createObjectsInOffloadingStorage(t, ctx, offloadingClient, prefix, filesToUpload)

		res := offloadingClient.TryDelete(ctx, prefix, []string{})
		require.Empty(t, res)

		// Validate uploaded files are deleted
		uploadedFiles, _ := offloadingClient.List(ctx, prefix)
		require.ElementsMatch(t, filesToUpload, uploadedFiles)
	})

	t.Run("Delete objects", func(t *testing.T) {
		prefix := "test-delete" + testhelper.TempDir(t)

		filesToUpload := []string{"obj1.txt", "obj2.txt"}
		createObjectsInOffloadingStorage(t, ctx, offloadingClient, prefix, filesToUpload)

		res := offloadingClient.TryDelete(ctx, prefix, []string{"obj1.txt", "obj2.txt", "obj3.txt"})
		expectedRes := map[string]error{
			prefix + "/obj1.txt": nil,
			prefix + "/obj2.txt": nil,
			prefix + "/obj3.txt": gs.ErrObjectNotExist,
		}
		require.Equal(t, expectedRes, res)
		// Validate uploaded files are deleted
		uploadedFiles, _ := offloadingClient.List(ctx, prefix)
		require.Empty(t, uploadedFiles)
	})
}

func TestOffloadingStorageGcpClient_List(t *testing.T) {
	t.Parallel()
	ctx := testhelper.Context(t)

	client, svr := setupGcsEmulator(t, ctx)
	defer teardownGcsEmulator(t, client, svr)
	bucket := "test-bucket"
	offloadingClient := NewOffloadingStorageGcpClient(client, bucket)

	// Create a placeholder object first. This is because the emulator behaves
	// differently from a real GCP bucket. It requires storing something to ensure
	// the bucket's existence. Without this placeholder, operations like "No existing prefix"
	// and "Empty prefix" may fail with an error indicating the bucket does not exist.
	// In contrast, a real GCP bucket would return no error and simply provide an empty result.
	// To ensure the test behaves consistently with a real GCP environment, we add
	// placeholder data here to confirm the bucket's existence.
	prefix := "test-list-to-create-bucket"
	filesToUpload := []string{"i-am-just-a-place-holder.txt"}
	createObjectsInOffloadingStorage(t, ctx, offloadingClient, prefix, filesToUpload)

	t.Run("List existing objects", func(t *testing.T) {
		prefix := "test-list-create-something"

		filesToUpload := []string{"obj1.txt", "obj2.txt", "obj3.txt"}
		createObjectsInOffloadingStorage(t, ctx, offloadingClient, prefix, filesToUpload)

		// Validate uploaded files
		uploadedFiles, _ := offloadingClient.List(ctx, prefix)
		require.ElementsMatch(t, filesToUpload, uploadedFiles)
	})
	t.Run("List empty folder", func(t *testing.T) {
		// must end with "/" to be a folder
		prefix := "test-list-empty-folder/"

		contentType := `inode/directory`
		obj := offloadingClient.bucketClient.Object(prefix)
		writer := obj.NewWriter(ctx)
		writer.ObjectAttrs.ContentType = contentType
		_, err := writer.Write(nil)
		require.NoError(t, err)
		err = writer.Close()
		require.NoError(t, err)

		// Validate uploaded files
		uploadedFiles, err := offloadingClient.List(ctx, prefix)
		require.NoError(t, err)
		require.Empty(t, uploadedFiles)
	})

	t.Run("Empty prefix", func(t *testing.T) {
		prefix := ""
		res, err := offloadingClient.List(ctx, prefix)
		require.Empty(t, res)
		require.NoError(t, err)
	})
	t.Run("No existing prefix", func(t *testing.T) {
		prefix := "i/dont/existing"
		res, err := offloadingClient.List(ctx, prefix)
		require.Empty(t, res)
		require.NoError(t, err)
	})
}

func TestOffloadingStorageGcpClient_HasObjects(t *testing.T) {
	t.Parallel()
	ctx := testhelper.Context(t)

	client, svr := setupGcsEmulator(t, ctx)
	defer teardownGcsEmulator(t, client, svr)

	bucket := "test-bucket"
	offloadingClient := NewOffloadingStorageGcpClient(client, bucket)

	t.Run("Existing objects", func(t *testing.T) {
		prefix := "test-has-objects"
		filesToUpload := []string{"obj1.txt", "obj2.txt", "obj3.txt"}
		createObjectsInOffloadingStorage(t, ctx, offloadingClient, prefix, filesToUpload)
		// Validate uploaded files
		hasObjects, err := offloadingClient.HasObjects(ctx, prefix)
		require.True(t, hasObjects)
		require.NoError(t, err)
	})
	t.Run("Empty folder", func(t *testing.T) {
		prefix := "test-has-objects-empty-folder"

		contentType := `inode/directory`
		obj := offloadingClient.bucketClient.Object(prefix)
		writer := obj.NewWriter(ctx)
		writer.ObjectAttrs.ContentType = contentType
		_, err := writer.Write(nil)
		require.NoError(t, err)
		err = writer.Close()
		require.NoError(t, err)

		// Validate uploaded files
		hasObjects, err := offloadingClient.HasObjects(ctx, prefix)
		require.False(t, hasObjects)
		require.NoError(t, err)
	})
}

func TestOffloadingStorageGcpClient_Download(t *testing.T) {
	t.Parallel()
	ctx := testhelper.Context(t)

	client, svr := setupGcsEmulator(t, ctx)
	defer teardownGcsEmulator(t, client, svr)
	bucket := "test-bucket"
	offloadingClient := NewOffloadingStorageGcpClient(client, bucket)

	prefix := "test-download"
	filesToUpload := []string{"obj1.txt", "obj2.txt"}
	createObjectsInOffloadingStorage(t, ctx, offloadingClient, prefix, filesToUpload)

	t.Run("Download existing objects", func(t *testing.T) {
		localDir := testhelper.TempDir(t)
		filesToDownload := []string{"obj1.txt", "obj2.txt"}
		for _, file := range filesToDownload {
			err := offloadingClient.Download(ctx, filepath.Join(prefix, file), filepath.Join(localDir, file))
			require.NoError(t, err)
			require.FileExists(t, filepath.Join(localDir, file))
		}
	})

	t.Run("Download nonexistent objects", func(t *testing.T) {
		localDir := testhelper.TempDir(t)
		err := offloadingClient.Download(ctx, filepath.Join(prefix, "i-dont-exist"), filepath.Join(localDir, "i-dont-exist"))
		require.Error(t, err)
	})

	t.Run("Download nonexistent folder", func(t *testing.T) {
		prefix := "test-download-nonexistent-folder"
		localDir := testhelper.TempDir(t)
		err := offloadingClient.Download(ctx, filepath.Join(prefix, "obj1.txt"), filepath.Join(localDir, "obj1.txt"))
		require.Error(t, err)
	})
}

// setupGcsEmulator sets up an in-memory Google bucket emulator
func setupGcsEmulator(t *testing.T, ctx context.Context) (*gs.Client, *gcsemu.Server) {
	svr, err := gcsemu.NewServer("localhost:0", gcsemu.Options{})
	require.NoError(t, err)

	// gcsemu.NewClient will look at this env var to figure out what host/port to talk to
	err = os.Setenv("GCS_EMULATOR_HOST", svr.Addr) //nolint
	require.NoError(t, err)

	client, err := gcsemu.NewClient(ctx)
	require.NoError(t, err)
	return client, svr
}

// createObjectsInOffloadingStorage creates objects in the offloading storage with the given prefix.
func createObjectsInOffloadingStorage(t *testing.T, ctx context.Context, client OffloadingStorageClient, prefix string, objects []string) {
	dir := testhelper.TempDir(t)
	errCh := make(chan error)
	var wg sync.WaitGroup
	for _, f := range objects {
		wg.Add(1)
		go func(file string) {
			defer wg.Done()
			err := os.WriteFile(filepath.Join(dir, file), []byte("hello world from "+f), 0o666)
			require.NoError(t, err)
			errCh <- client.Upload(ctx, filepath.Join(dir, file), prefix)
		}(f)
	}

	// Close the error channel once all goroutines are done
	go func() {
		wg.Wait()
		close(errCh) // Close the channel after all goroutines finish
	}()

	// Process errors from the channel
	for err := range errCh {
		require.NoError(t, err) // Handle any errors
	}
}

// teardownGcsEmulator close in-memory Google bucket emulator and its client
func teardownGcsEmulator(t *testing.T, client *gs.Client, svr *gcsemu.Server) {
	err := client.Close()
	require.NoError(t, err)
	svr.Close()
}

func TestUploadToOffloadingStorage(t *testing.T) {

	t.Parallel()
	ctx := testhelper.Context(t)

	client, svr := setupGcsEmulator(t, ctx)
	defer teardownGcsEmulator(t, client, svr)
	bucket := "blob_offloads"
	offloadingClient := NewOffloadingStorageGcpClient(client, bucket)

	// Create a placeholder object first. This is because the emulator behaves
	// differently from a real GCP bucket. It requires storing something to ensure
	// the bucket's existence. Without this placeholder, operations like "No existing prefix"
	// and "Empty prefix" may fail with an error indicating the bucket does not exist.
	// In contrast, a real GCP bucket would return no error and simply provide an empty result.
	// To ensure the test behaves consistently with a real GCP environment, we add
	// placeholder data here to confirm the bucket's existence.
	prefix := "test-list-to-create-bucket"
	createObjectsInOffloadingStorage(t, ctx, offloadingClient, prefix, []string{"i-am-just-a-place-holder.txt"})

	tempDirFrom := testhelper.TempDir(t)
	var filesToUpload []string
	for i := 0; i < 5; i++ {
		suffix := "success"
		if i%2 == 0 {
			suffix = "error"
		}
		file := filepath.Join(tempDirFrom, fmt.Sprintf("file.%d.%s", i, suffix))
		err := os.WriteFile(file, []byte("content"), 0644)
		filesToUpload = append(filesToUpload, file)
		require.NoError(t, err)
	}

	t.Run("fail if not empty", func(t *testing.T) {
		nonEmptyPrefix := "testing-not-empty"
		createObjectsInOffloadingStorage(t, ctx, offloadingClient, nonEmptyPrefix, []string{"obj1.txt"})

		_, err := UploadToOffloadingStorage(ctx, offloadingClient, tempDirFrom, nonEmptyPrefix)
		require.Error(t, err)
	})

	// TODO change to emulator
	t.Run("upload to emulator", func(t *testing.T) {
		res, err := UploadToOffloadingStorage(ctx, offloadingClient, tempDirFrom, "testing")
		require.NoError(t, err)
		require.ElementsMatch(t, res.Succeeded, filesToUpload)
		offloadingClient.TryDelete(ctx, "testing", res.Succeeded)
	})

	t.Run("upload with customer uploader", func(t *testing.T) {
		bucket := testhelper.TempDir(t)
		mockClient := newMockOffloadingStorageClient(t, bucket)
		res, err := UploadToOffloadingStorage(ctx, mockClient, tempDirFrom, "testing")
		require.NoError(t, err)
		//fmt.Println("res.Succeeded: ", res.Succeeded)
		//fmt.Println("res.Failed: ", res.Failed)
		//fmt.Println("res.Cancelled: ", res.Cancelled)
		require.ElementsMatch(t, res.Succeeded,
			[]string{filepath.Join(tempDirFrom, "file.0.error"), filepath.Join(tempDirFrom, "file.1.success")})
		require.ElementsMatch(t, res.Failed,
			[]string{filepath.Join(tempDirFrom, "file.2.error")})
		require.ElementsMatch(t, res.Cancelled,
			[]string{filepath.Join(tempDirFrom, "file.3.success"), filepath.Join(tempDirFrom, "file.4.error")})

		hasObjects, err := mockClient.HasObjects(ctx, "testing")
		require.NoError(t, err)
		require.False(t, hasObjects)
	})

}

// TODO
func TestDownloadFromOffloadingStorage(t *testing.T) {

	t.Parallel()
	ctx := testhelper.Context(t)

	client, svr := setupGcsEmulator(t, ctx)
	defer teardownGcsEmulator(t, client, svr)
	bucket := "test-download-from-offloading-storage"
	offloadingClient := NewOffloadingStorageGcpClient(client, bucket)

	prefix := "test-download"
	filesToUpload := []string{"obj1.txt", "obj2.txt"}
	createObjectsInOffloadingStorage(t, ctx, offloadingClient, prefix, filesToUpload)
	// TODO emulaotr
	t.Run("can download", func(t *testing.T) {
		localDir := testhelper.TempDir(t)
		_, err := DownloadFromOffloadStorage(ctx, offloadingClient, prefix, localDir)
		require.NoError(t, err)
	})

	t.Run("nonexistent dir", func(t *testing.T) {
		localDir := testhelper.TempDir(t)
		_, err := DownloadFromOffloadStorage(ctx, offloadingClient, "nonexistent", localDir)
		require.Error(t, err)
	})

	t.Run("Empty folder", func(t *testing.T) {
		prefix := "test-has-objects-empty-folder"
		localDir := testhelper.TempDir(t)

		contentType := `inode/directory`
		obj := offloadingClient.bucketClient.Object(prefix)
		writer := obj.NewWriter(ctx)
		writer.ObjectAttrs.ContentType = contentType
		_, err := writer.Write(nil)
		require.NoError(t, err)
		err = writer.Close()
		require.NoError(t, err)

		// Validate uploaded files
		_, err = DownloadFromOffloadStorage(ctx, offloadingClient, prefix, localDir)
		require.Error(t, err)

	})

	t.Run("download with customer downloader", func(t *testing.T) {
		bucket := testhelper.TempDir(t)
		prefix := "test-download-with-customer-downloader"
		bucketDir := filepath.Join(bucket, prefix)
		err := os.MkdirAll(bucketDir, 0750)
		require.NoError(t, err)

		// Fake write to bucket
		for i := 0; i < 5; i++ {
			suffix := "success"
			if i%2 == 0 {
				suffix = "error"
			}
			file := filepath.Join(bucketDir, fmt.Sprintf("file.%d.%s", i, suffix))
			err := os.WriteFile(file, []byte("content"), 0644)
			require.NoError(t, err)
		}

		localDir := testhelper.TempDir(t)
		mockClient := newMockOffloadingStorageClient(t, bucket)

		res, err := DownloadFromOffloadStorage(ctx, mockClient, prefix, localDir)
		require.Error(t, err)

		require.ElementsMatch(t, res.Succeeded,
			[]string{filepath.Join(bucketDir, "file.0.error"), filepath.Join(bucketDir, "file.1.success")})
		require.ElementsMatch(t, res.Failed,
			[]string{filepath.Join(bucketDir, "file.2.error")})
		require.ElementsMatch(t, res.Cancelled,
			[]string{filepath.Join(bucketDir, "file.3.success"), filepath.Join(bucketDir, "file.4.error")})

		// Object on the bucket should not be deleted
		hasObjects, err := mockClient.HasObjects(ctx, prefix)
		require.NoError(t, err)
		require.True(t, hasObjects)
	})
}
