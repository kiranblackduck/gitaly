package featureflag

// ReftableMigrationDryRun enables the reftable migration.
var ReftableMigrationDryRun = NewFeatureFlag(
	"reftable_migration_dryrun",
	"v17.9.0",
	"https://gitlab.com/gitlab-org/gitaly/-/issues/6521",
	false,
)
