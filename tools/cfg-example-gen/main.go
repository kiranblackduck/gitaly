package main

import (
	"log"

	"gitlab.com/gitlab-org/gitaly/tools/cfg-example-gen/analyzer"
)

func main() {
	loader := analyzer.NewLoader("../..")
	pkgAnalyzer, err := analyzer.NewAnalyzer(loader, "gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/config")
	if err != nil {
		log.Fatalf("unable to load pkg: %v", err)
	}

	target := "Cfg"
	_, err = pkgAnalyzer.LoadStructs(target)
	if err != nil {
		log.Fatalf("unable to load struct: %v", err)
	}

	loader.Print()
}
