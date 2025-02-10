package gitalybackup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/pelletier/go-toml"
	cli "github.com/urfave/cli/v2"
	"gitlab.com/gitlab-org/gitaly/v16/internal/backup"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/grpc/client"
	"gitlab.com/gitlab-org/gitaly/v16/internal/log"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
)

const gitlabConfigPath = "/var/opt/gitlab/gitaly/config.toml"

type storageInfo struct {
	StorageName  string
	RelativePath string
}
type serverRepository struct {
	storage.ServerInfo
	StorageName   string `json:"storage_name"`
	RelativePath  string `json:"relative_path"`
	GlProjectPath string `json:"gl_project_path"`
}

type createSubcommand struct {
	backupPath      string
	parallel        int
	parallelStorage int
	layout          string
	incremental     bool
	backupID        string
	serverSide      bool
	backupupAll     bool
}

func (cmd *createSubcommand) flags(ctx *cli.Context) {
	cmd.backupPath = ctx.String("path")
	cmd.parallel = ctx.Int("parallel")
	cmd.parallelStorage = ctx.Int("parallel-storage")
	cmd.layout = ctx.String("layout")
	cmd.incremental = ctx.Bool("incremental")
	cmd.backupID = ctx.String("id")
	cmd.serverSide = ctx.Bool("server-side")
	cmd.backupupAll = ctx.Bool("all-repositories")
}

func createFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:  "path",
			Usage: "repository backup path",
		},
		&cli.IntFlag{
			Name:  "parallel",
			Usage: "maximum number of parallel backups",
			Value: runtime.NumCPU(),
		},
		&cli.IntFlag{
			Name:  "parallel-storage",
			Usage: "maximum number of parallel backups per storage. Note: actual parallelism when combined with `-parallel` depends on the order the repositories are received.",
			Value: 2,
		},
		&cli.StringFlag{
			Name:  "layout",
			Usage: "how backup files are located. One of manifest, pointer, or legacy.",
			Value: "manifest",
		},
		&cli.BoolFlag{
			Name:  "incremental",
			Usage: "creates an incremental backup if possible.",
			Value: false,
		},
		&cli.StringFlag{
			Name:  "id",
			Usage: "the backup ID used when creating a full backup.",
			Value: time.Now().UTC().Format("20060102150405"),
		},
		&cli.BoolFlag{
			Name:  "server-side",
			Usage: "use server-side backups.",
			Value: false,
		},
	}
}

func newCreateCommand() *cli.Command {
	return &cli.Command{
		Name:   "create",
		Usage:  "Create backup file",
		Action: createAction,
		Flags:  createFlags(),
	}
}

func createAction(cctx *cli.Context) error {
	logger, err := log.Configure(cctx.App.Writer, "json", "info")
	if err != nil {
		fmt.Printf("configuring logger failed: %v", err)
		return err
	}

	ctx, err := storage.InjectGitalyServersEnv(context.Background())
	if err != nil {
		logger.Error(err.Error())
		return err
	}

	subcmd := createSubcommand{}

	subcmd.flags(cctx)

	if err := subcmd.run(ctx, logger, cctx.App.Reader); err != nil {
		logger.Error(err.Error())
		return err
	}
	return nil
}

func (cmd *createSubcommand) run(ctx context.Context, logger log.Logger, stdin io.Reader) error {
	pool := client.NewPool(client.WithDialOptions(client.UnaryInterceptor(), client.StreamInterceptor()))
	defer func() {
		_ = pool.Close()
	}()

	var manager backup.Strategy
	if cmd.serverSide {
		if cmd.backupPath != "" {
			return fmt.Errorf("create: path cannot be used with server-side backups")
		}

		manager = backup.NewServerSideAdapter(pool)
	} else {
		sink, err := backup.ResolveSink(ctx, cmd.backupPath)
		if err != nil {
			return fmt.Errorf("create: resolve sink: %w", err)
		}

		locator, err := backup.ResolveLocator(cmd.layout, sink)
		if err != nil {
			return fmt.Errorf("create: resolve locator: %w", err)
		}

		manager = backup.NewManager(sink, logger, locator, pool)
	}

	var opts []backup.PipelineOption
	if cmd.parallel > 0 || cmd.parallelStorage > 0 {
		opts = append(opts, backup.WithConcurrency(cmd.parallel, cmd.parallelStorage))
	}
	pipeline, err := backup.NewPipeline(logger, opts...)
	if err != nil {
		return fmt.Errorf("create pipeline: %w", err)
	}

	decoder := json.NewDecoder(stdin)
	if cmd.backupupAll {
		return cmd.pipeAll(ctx, manager, pipeline)
	}
	return cmd.pipeEntry(ctx, decoder, manager, pipeline)

}

func (cmd *createSubcommand) pipeAll(ctx context.Context, manager backup.Strategy, pipeline *backup.Pipeline) error {

	serverRepositories, err := getAllRepositories()
	if err != nil {
		return fmt.Errorf("create: get all repositories: %w", err)
	}
	for _, sr := range serverRepositories {

		repo := gitalypb.Repository{
			StorageName:   sr.StorageName,
			RelativePath:  sr.RelativePath,
			GlProjectPath: sr.GlProjectPath,
		}
		pipeline.Handle(ctx, backup.NewCreateCommand(manager, backup.CreateRequest{
			Server:           sr.ServerInfo,
			Repository:       &repo,
			VanityRepository: &repo,
			Incremental:      cmd.incremental,
			BackupID:         cmd.backupID,
		},
		))
	}

	if _, err := pipeline.Done(); err != nil {
		return fmt.Errorf("create: %w", err)

	}
	return nil
}

func (cmd *createSubcommand) pipeEntry(ctx context.Context, decoder *json.Decoder, manager backup.Strategy, pipeline *backup.Pipeline) error {

	for {
		var sr serverRepository
		if err := decoder.Decode(&sr); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("create: %w", err)
		}
		repo := gitalypb.Repository{
			StorageName:   sr.StorageName,
			RelativePath:  sr.RelativePath,
			GlProjectPath: sr.GlProjectPath,
		}
		pipeline.Handle(ctx, backup.NewCreateCommand(manager, backup.CreateRequest{
			Server:           sr.ServerInfo,
			Repository:       &repo,
			VanityRepository: &repo,
			Incremental:      cmd.incremental,
			BackupID:         cmd.backupID,
		}))
	}

	if _, err := pipeline.Done(); err != nil {
		return fmt.Errorf("create: %w", err)
	}
	return nil
}

func getHashedStoragePaths() ([]storageInfo, error) {
	var repoInfo []storageInfo

	configData, err := os.ReadFile(gitlabConfigPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	config, err := toml.Load(string(configData))
	if err != nil {
		return nil, fmt.Errorf("failed to parse TOML: %w", err)
	}

	storagesRaw := config.Get("storage")
	if storagesRaw == nil {
		return nil, fmt.Errorf("storage section not found in config")
	}

	storages, ok := storagesRaw.([]*toml.Tree)
	if !ok {
		return nil, fmt.Errorf("failed to parse storage section")
	}

	for _, storage := range storages {
		name, nameOK := storage.Get("name").(string)
		path, pathOK := storage.Get("path").(string)

		if nameOK && pathOK {
			repoInfo = append(repoInfo, storageInfo{
				StorageName:  name,
				RelativePath: filepath.Join(path, "@hashed"), // Ensure we scan @hashed
			})
		}
	}

	return repoInfo, nil
}

func getAllRepositories() ([]serverRepository, error) {
	repoHashesInfo, err := getHashedStoragePaths()
	if err != nil {
		return nil, err
	}

	var serverRepositories []serverRepository

	for _, repoHashInfo := range repoHashesInfo {

		err := filepath.WalkDir(repoHashInfo.RelativePath, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}

			if filepath.Ext(path) == ".git" && !d.IsDir() {
				serverRepositories = append(serverRepositories, serverRepository{StorageName: repoHashInfo.StorageName,
					RelativePath:  path,
					GlProjectPath: ""})
			}
			return nil
		})

		if err != nil {
			return nil, err
		}
	}

	return serverRepositories, nil
}
