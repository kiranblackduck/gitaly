package main

import (
	"fmt"
	"github.com/joshdk/go-junit"
	"log"
	"os"
	"strings"
)

type FlakyTest struct {
	GoVersion string
	Package   string
	TestName  string
	Log       string
}

func Detect(filename string) ([]FlakyTest, error) {
	suites, err := junit.IngestFile(filename)
	if err != nil {
		return nil, fmt.Errorf("ingest test report: %w", err)
	}

	testsByBaseName := make(map[string][]int)

	var flakes []FlakyTest
	for _, suite := range suites {
		if suite.Totals.Failed == 0 {
			continue
		}

		for _, test := range suite.Tests {
			if test.Status != junit.StatusFailed {
				continue
			}

			// We track the base name of each test so failures in table tests can be
			// deduplicated later on.
			// The test output records two failures for each table test failure; one
			// for the specific test case, and another for the function. For example,
			// if `TestFlakyTableTest/test-one` failed, the report will contain two
			// failures:
			//
			// - TestFlakyTableTest/test-one
			// - TestFlakyTableTest
			//
			// We want to keep only the more specific failure.
			baseName := strings.Split(test.Name, "/")[0]
			idx := len(flakes)
			testsByBaseName[baseName] = append(testsByBaseName[baseName], idx)

			flakes = append(flakes, FlakyTest{
				GoVersion: suite.Properties["go.version"],
				Package:   suite.Name,
				TestName:  test.Name,
				Log:       test.Error.Error(),
			})
		}
	}

	var filteredFlakes []FlakyTest
	for _, idxs := range testsByBaseName {
		if len(idxs) == 1 {
			// Not a table test
			filteredFlakes = append(filteredFlakes, flakes[idxs[0]])
			continue
		}

		for _, idx := range idxs {
			// Keep only the tests with a name containing a slash, since
			// that represents the more specific failure.
			if strings.Contains(flakes[idx].TestName, "/") {
				filteredFlakes = append(filteredFlakes, flakes[idx])
			}
		}
	}

	return filteredFlakes, nil
}

func main() {
	if len(os.Args) < 3 {
		log.Fatal("Usage: flake-detector <junit.xml> <CI job name>")
	}

	ciJobName := os.Args[2]
	log.Printf("Processing CI job %q\n", ciJobName)

	junitReport := os.Args[1]
	log.Printf("Reading report %q\n", junitReport)

	flakyTests, err := Detect(junitReport)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println(flakyTests)
}
