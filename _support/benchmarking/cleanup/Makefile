# PROJECT is the name of the GCP project where the resources are
PROJECT=gitaly-benchmark-0150d6cf

# REGION is the region where the resources are created
REGION=us-central1

# NAME is the name that will be given to the functions and scheduled job
NAME=benchmark-cleanup

.PHONY: publish
publish:
	gcloud functions deploy ${NAME} \
		--gen2 \
		--runtime=go124 \
		--region=${REGION} \
		--source=. \
		--entry-point=Run \
		--trigger-http \
		--allow-unauthenticated

	gcloud scheduler jobs create http ${NAME} \
        --location=${REGION} \
        --schedule="* * * * *" \
        --uri="https://${REGION}-${PROJECT}.cloudfunctions.net/${NAME}" \
        --http-method=POST \
        --headers="Content-Type=application/text" \
        --message-body='' \
        --time-zone="America/New_York"
