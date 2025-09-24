package manager

import (
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/housekeeping/config"
)

// Repack sets repacking housekeeping task as a part of the transaction.
func (m *RepositoryManager) Repack(repackConfig config.RepackObjectsConfig, runHousekeeping *config.RunHousekeeping) {
	if runHousekeeping == nil {
		runHousekeeping = &config.RunHousekeeping{}
	}
	runHousekeeping.Repack = config.NewRunRepack(repackConfig)
}

// PackRefs sets pack-refs housekeeping task as a part of the transaction. The transaction can only runs other
// housekeeping tasks in the same transaction. No other updates are allowed.
func (m *RepositoryManager) PackRefs(runHousekeeping *config.RunHousekeeping) {
	if runHousekeeping == nil {
		runHousekeeping = &config.RunHousekeeping{}
	}
	runHousekeeping.PackRefs = config.NewRunPackRefs()
}
