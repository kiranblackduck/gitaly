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

func Instances(ctx context.Context) error {
	// Create instance client
	instancesClient, err := compute.NewInstancesRESTClient(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = instancesClient.Close() }()

	// We will delete all instances concurrently
	// and wait for all operations to be finish
	wg := sync.WaitGroup{}

	// Collect errors from deleting instances
	errCh := make(chan error, 1)

	// Iterate through matching instances
	it := instancesClient.List(ctx, &computepb.ListInstancesRequest{
		Filter:  &labelFilter,
		Project: GcpProjectID,
		Zone:    GcpZone,
	})
	for {
		instance, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return err
		}

		creationTime, err := time.Parse(time.RFC3339, *instance.CreationTimestamp)
		if err != nil {
			return err
		}

		if creationTime.After(cutOffDate) {
			continue
		}

		wg.Add(1)
		go func(i *computepb.Instance) {
			defer wg.Done()

			// Delete the instance
			deleteReq := &computepb.DeleteInstanceRequest{
				Project:  GcpProjectID,
				Zone:     GcpZone,
				Instance: i.GetName(),
			}

			op, err := instancesClient.Delete(ctx, deleteReq)
			if err != nil {
				errCh <- fmt.Errorf("error deleting instance %q: %v", i.GetName(), err)
				return
			}

			// Wait for the operation to complete (optional)
			if err := op.Wait(ctx); err != nil {
				errCh <- fmt.Errorf("error waiting for instance %s deletion: %v", i.GetName(), err)
				return
			}
			log.Println("Deleted instance", i.GetName())
		}(instance)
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
