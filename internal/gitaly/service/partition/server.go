package partition

import (
	"gitlab.com/gitlab-org/gitaly/v16/internal/backup"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/service"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/counter"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/transaction"
	"gitlab.com/gitlab-org/gitaly/v16/internal/log"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
)

type server struct {
	gitalypb.UnimplementedPartitionServiceServer
	logger            log.Logger
	locator           storage.Locator
	txManager         transaction.Manager
	node              storage.Node
	backupSink        *backup.Sink
	repositoryCounter *counter.RepositoryCounter
}

// NewServer creates a new instance of a gRPC repo server
func NewServer(deps *service.Dependencies) gitalypb.PartitionServiceServer {
	return &server{
		logger:            deps.GetLogger(),
		locator:           deps.GetLocator(),
		txManager:         deps.GetTxManager(),
		node:              deps.GetNode(),
		backupSink:        deps.GetBackupSink(),
		repositoryCounter: deps.GetRepositoryCounter(),
	}
}
