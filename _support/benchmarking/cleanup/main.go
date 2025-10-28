package cleanup

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/GoogleCloudPlatform/functions-framework-go/functions"
)

const (
	// GcpProjectID is the ID of the GCP project.
	GcpProjectID = "gitaly-benchmark-0150d6cf"

	// GcpZone is the ID of the GCP zone in which resources are.
	GcpZone = "us-central1-a"
)

var (
	// cutOffDate is the date before which resources are deleted
	// Currently this is set to a week ago (ie: minus 7 days)
	cutOffDate = time.Now().AddDate(0, 0, -7)

	// labelFilter is the filter used to find resources to delete. This label
	// is set by the Terraform project in /_support/benchmark/terraform
	labelFilter = fmt.Sprintf("labels.%s=%s", "benchmark", "gitaly")
)

type ResourceCleaner func(ctx context.Context) error

func init() {
	// Register an HTTP function with the Functions Framework
	functions.HTTP("Run", run)
}

// Function myHTTPFunction is an HTTP handler
func run(w http.ResponseWriter, r *http.Request) {
	ctx := context.Background()

	// Resources will be deleted in order
	// they are registered here.
	funcs := []ResourceCleaner{
		Instances,
		Disks,
	}

	for _, f := range funcs {
		if err := f(ctx); err != nil {
			http.Error(w, fmt.Sprintf("Error: %v", err), http.StatusInternalServerError)
			return
		}
	}

	return
}
