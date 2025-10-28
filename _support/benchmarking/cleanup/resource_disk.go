package cleanup

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	compute "cloud.google.com/go/compute/apiv1"
	"cloud.google.com/go/compute/apiv1/computepb"
	"google.golang.org/api/iterator"
)

func Disks(ctx context.Context) error {
	// Create a disks client
	disksClient, err := compute.NewDisksRESTClient(ctx)
	if err != nil {
		return fmt.Errorf("failed to create disks client: %w", err)
	}
	defer func() { _ = disksClient.Close() }()

	// We will delete all instances concurrently
	// and wait for all operations to be finish
	wg := sync.WaitGroup{}

	// Collect errors from deleting instances
	errCh := make(chan error, 1)

	// Iterate through disks
	diskList := disksClient.List(ctx, &computepb.ListDisksRequest{
		Filter:  &labelFilter,
		Project: GcpProjectID,
		Zone:    GcpZone,
	})

	for {
		disk, err := diskList.Next()
		if err != nil {
			if err == iterator.Done {
				break
			}
			return fmt.Errorf("error fetching next disk from iterator: %w", err)
		}

		creationTime, err := time.Parse(time.RFC3339, *disk.CreationTimestamp)
		if err != nil {
			errCh <- fmt.Errorf("error parsing disk creation time: %w", err)
			continue
		}

		if creationTime.After(cutOffDate) {
			continue
		}

		wg.Add(1)
		go func(d *computepb.Disk) {
			defer wg.Done()

			deleteReq := &computepb.DeleteDiskRequest{
				Project: GcpProjectID,
				Zone:    GcpZone,
				Disk:    d.GetName(),
			}

			op, err := disksClient.Delete(ctx, deleteReq)
			if err != nil {
				errCh <- fmt.Errorf("error deleting disk '%s': %v", d.GetName(), err)
				return
			}

			// Wait for the operation to complete (optional)
			if err := op.Wait(ctx); err != nil {
				errCh <- fmt.Errorf("error waiting for disk '%s' deletion: %v", d.GetName(), err)
				return
			}
			log.Println("Deleted disk", d.GetName())
		}(disk)
	}

	go func() {
		defer close(errCh)
		wg.Wait()
	}()

	var allErrs error
	for err = range errCh {
		if err != nil {
			allErrs = errors.Join(allErrs, err)
		}
	}
	return allErrs
}
