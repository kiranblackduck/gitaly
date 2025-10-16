package gitaly

import (
	"github.com/urfave/cli/v3"
)

func newClusterCommand() *cli.Command {
	return &cli.Command{
		Name:  "cluster",
		Usage: "manage Raft cluster operations",
		UsageText: `gitaly cluster <subcommand> [options]

Manage Raft cluster operations such as adding replicas, removing replicas,
and viewing cluster information.`,
		Description: `The cluster command provides tools for managing Gitaly's Raft-based
replication clusters. Use these commands to safely add or remove replicas,
monitor cluster health, and perform cluster maintenance operations.`,
		Commands: []*cli.Command{
			newClusterAddReplicaCommand(),
		},
	}
}
