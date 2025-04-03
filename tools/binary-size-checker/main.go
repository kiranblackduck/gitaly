package main

import (
	"fmt"
	"log"
	"os"
)

func main() {
	//app := cli.App{
	//	Name:            "test-boot",
	//	Usage:           "smoke-test the bootup process of Gitaly",
	//	Action:          testBoot,
	//	HideHelpCommand: true,
	//	Flags: []cli.Flag{
	//		&cli.BoolFlag{
	//			Name:  "bundled-git",
	//			Usage: "Set up Gitaly with bundled Git binaries",
	//		},
	//		&cli.PathFlag{
	//			Name:  "gitaly-directory",
	//			Usage: "Path of the Gitaly directory.",
	//			Value: ".",
	//		},
	//	},
	//	Before: func(ctx *cli.Context) error {
	//		if ctx.Args().Present() {
	//			_ = cli.ShowSubcommandHelp(ctx)
	//			return cli.Exit("this command does not accept positional arguments", 1)
	//		}
	//
	//		return nil
	//	},
	//}
	//
	//if err := app.Run(os.Args); err != nil {
	//	log.Fatal(err)
	//}
	info, _ := os.Stat("./_build/bin/gitaly")
	threshold := int64(280000000)
	if info.Size() > threshold {
		log.Fatal(fmt.Errorf("gitaly binary size (%d) is over %d",
			info.Size(), threshold))
	}
}
