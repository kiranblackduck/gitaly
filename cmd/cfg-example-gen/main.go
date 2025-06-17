package main

import (
	"log"

	"github.com/pelletier/go-toml/v2"
)

func main() {
	cfg := getFakeData()

	cfgMap, err := NewCfgExtractor(cfg, false).Run()
	if err != nil {
		log.Fatalf("failed to extract configuration: %v", err)
	}

	output, err := toml.Marshal(&cfgMap)
	if err != nil {
		log.Fatalf("failed to marshal configuration to TOML: %v", err)
	}

	log.Printf("Output:\n%s", output)
}
