package main

import (
	"log"
	"os"

	cli "gitlab.com/gitlab-org/gitaly/v17/internal/cli/praefect"
)

func main() {
	if err := cli.NewApp().Run(os.Args); err != nil {
		log.Fatal(err)
	}
}
