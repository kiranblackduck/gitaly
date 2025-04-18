package partition

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/mode"
	"gitlab.com/gitlab-org/gitaly/v16/internal/structerr"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
)

// RestorePartition restores a partition from a backup tar file located in configured backup sink.
func (s *server) RestorePartition(ctx context.Context, in *gitalypb.RestorePartitionRequest) (_ *gitalypb.RestorePartitionResponse, returnErr error) {
	if s.backupSink == nil {
		return nil, structerr.NewFailedPrecondition("restore partition: server-side backups are not configured")
	}

	tx := storage.ExtractTransaction(ctx)
	if tx == nil {
		return nil, structerr.NewInternal("restore partition: transaction not initialized")
	}

	manifestRelativePath := filepath.Join("partition-manifests", in.GetStorageName(), in.GetPartitionId()+".json")
	entry, err := s.getLatestBackupEntry(ctx, manifestRelativePath)
	if err != nil {
		return nil, fmt.Errorf("get backup entry: %w", err)
	}

	backupReader, err := s.backupSink.GetReader(ctx, entry.Path)
	if err != nil {
		return nil, fmt.Errorf("get backup reader: %w", err)
	}
	defer backupReader.Close()

	// Create a temporary directory for the extraction
	tempDir, err := os.MkdirTemp("", "gitaly-restore-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer func() {
		err := os.RemoveAll(tempDir)
		if err != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("remove temp dir: %w", err))
		}
	}()

	if err := extractBackup(backupReader, tempDir); err != nil {
		return nil, fmt.Errorf("extract backup: %w", err)
	}

	fsRoot := tx.FS().Root()
	repoRelPath := in.GetRepository().GetRelativePath()
	repoAbsPath := filepath.Join(fsRoot, repoRelPath)

	// Verify the repository exists in the temp directory
	tempRepoPath := filepath.Join(tempDir, repoRelPath)
	if _, err := os.Stat(tempRepoPath); os.IsNotExist(err) {
		return nil, fmt.Errorf("repository not found in backup at path: %s", repoRelPath)
	}

	// Physically remove the target directory if it exists
	if err := os.RemoveAll(repoAbsPath); err != nil {
		return nil, fmt.Errorf("remove existing repository: %w", err)
	}

	// Copy the repository structure from temp to target using transaction-aware operations
	if err := filepath.Walk(tempDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Get path relative to the temp directory
		relPath, err := filepath.Rel(tempDir, path)
		if err != nil {
			return fmt.Errorf("get relative path: %w", err)
		}

		// Skip if this is not within the repository relative path
		if !strings.HasPrefix(relPath, repoRelPath) {
			return nil
		}

		targetPath := filepath.Join(fsRoot, relPath)

		if info.IsDir() {
			// Also create the physical directory for subsequent file operations
			if err := os.MkdirAll(targetPath, info.Mode()); err != nil {
				return fmt.Errorf("create directory %s: %w", relPath, err)
			}

			// For directories, record creation in transaction
			if err := storage.RecordDirectoryCreation(tx.FS(), relPath); err != nil {
				return fmt.Errorf("record directory creation for %s: %w", relPath, err)
			}

			return nil
		} else if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return fmt.Errorf("read symlink: %w", err)
			}

			// Remove existing file/symlink if it exists
			if _, err := os.Lstat(targetPath); err == nil {
				if err := os.Remove(targetPath); err != nil {
					return fmt.Errorf("remove existing file: %w", err)
				}
			}

			// Create the physical symlink
			if err := os.Symlink(linkTarget, targetPath); err != nil {
				return fmt.Errorf("create symlink %s -> %s: %w", relPath, linkTarget, err)
			}

			return nil
		} else {
			srcFile, err := os.Open(path)
			if err != nil {
				return fmt.Errorf("open source file: %w", err)
			}
			defer srcFile.Close()

			// Create the physical file with original permissions
			dstFile, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
			if err != nil {
				return fmt.Errorf("create target file: %w", err)
			}
			defer dstFile.Close()

			if _, err := io.Copy(dstFile, srcFile); err != nil {
				return fmt.Errorf("copy file content: %w", err)
			}

			// Record the file in the transaction
			if err := tx.FS().RecordFile(relPath); err != nil {
				return fmt.Errorf("record file creation for %s: %w", relPath, err)
			}

			return nil
		}
	}); err != nil {
		return nil, fmt.Errorf("copy repository structure: %w", err)
	}

	return &gitalypb.RestorePartitionResponse{}, nil
}

// extractBackup extracts the contents of a backup tar file to the specified directory.
// It returns any error encountered during extraction.
func extractBackup(reader io.Reader, destDir string) error {
	tarReader := tar.NewReader(reader)
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar header: %w", err)
		}

		// Partition state is stored in the fs folder of the archive,
		// therefore we need to skip the entries that are not in the "fs" directory.
		if !strings.HasPrefix(header.Name, "fs/") {
			continue
		}

		// Remove the "fs/" prefix
		relativePath := strings.TrimPrefix(header.Name, "fs/")
		targetPath := filepath.Join(destDir, relativePath)

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(targetPath, mode.Directory); err != nil {
				return fmt.Errorf("create directory %s: %w", relativePath, err)
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(targetPath), mode.Directory); err != nil {
				return fmt.Errorf("create parent directory for %s: %w", relativePath, err)
			}
			file, err := os.Create(targetPath)
			if err != nil {
				return fmt.Errorf("create file %s: %w", relativePath, err)
			}
			if _, err := io.Copy(file, tarReader); err != nil {
				file.Close()
				return fmt.Errorf("write file %s: %w", relativePath, err)
			}
			file.Close()
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(targetPath), mode.Directory); err != nil {
				return fmt.Errorf("create parent directory for symlink %s: %w", relativePath, err)
			}
			if err := os.Symlink(header.Linkname, targetPath); err != nil {
				return fmt.Errorf("create symlink %s -> %s: %w", relativePath, header.Linkname, err)
			}
		default:
			return fmt.Errorf("unsupported file type %d for %s", header.Typeflag, relativePath)
		}
	}

	return nil
}

func (s *server) getLatestBackupEntry(ctx context.Context, manifestRelativePath string) (*BackupEntry, error) {
	manifestReader, err := s.backupSink.GetReader(ctx, manifestRelativePath)
	if err != nil {
		return nil, fmt.Errorf("get backup manifest reader: %w", err)
	}
	defer manifestReader.Close()

	// Manifest file is in reverse chronological order, so first entry is latest
	var entry BackupEntry
	if err := json.NewDecoder(manifestReader).Decode(&entry); err != nil {
		return nil, fmt.Errorf("decode backup entry: %w", err)
	}

	return &entry, nil
}
