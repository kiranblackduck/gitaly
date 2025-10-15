resource "google_container_cluster" "cluster" {
  name     = var.gitaly_benchmarking_deployment_name
  location = var.experiment_config.benchmark_zone

  # We can't create a cluster with no node pool defined, but we want to only use
  # separately managed node pools. So we create the smallest possible default
  # node pool and immediately delete it.
  remove_default_node_pool = true
  initial_node_count       = 1
  deletion_protection = false

  workload_identity_config {
    workload_pool = "${var.project_id}.svc.id.goog"
  }

  network    = "default"
  subnetwork = "default"

  # Cluster addons
  addons_config {
    gce_persistent_disk_csi_driver_config {
      enabled = true
    }
  }

  # Cluster settings
  cluster_autoscaling {
    enabled = false
  }

  # Security settings
  master_auth {
    client_certificate_config {
      issue_client_certificate = false
    }
  }

  # Kubernetes version
  min_master_version = "1.31"
}

# Add a delay to ensure cluster is fully available
resource "time_sleep" "wait_10_seconds" {
  depends_on = [google_container_cluster.cluster]
  create_duration = "10s"
}

resource "google_container_node_pool" "gitlab_nodepool" {
  depends_on = [time_sleep.wait_10_seconds]
  name       = "${google_container_cluster.cluster.name}-node-pool"
  location = var.experiment_config.benchmark_zone
  cluster    = google_container_cluster.cluster.name
  node_count = 3

  node_config {
    oauth_scopes = [
      "https://www.googleapis.com/auth/cloud-platform"
    ]

    labels = {
      workload = "gitlab"
    }

    machine_type = "n2d-standard-4"
    disk_size_gb = 20
    disk_type    = "pd-standard"

    # Enable Workload Identity
    workload_metadata_config {
      mode = "GKE_METADATA"
    }

    # Shielded instance config
    shielded_instance_config {
      enable_secure_boot          = true
      enable_integrity_monitoring = true
    }

    metadata = {
      disable-legacy-endpoints = "true"
    }

    tags = ["gitaly"]
  }

  management {
    auto_repair  = true
    auto_upgrade = true
  }

  upgrade_settings {
    max_surge       = 1
    max_unavailable = 0
  }
}

# Gitaly Nodepool
resource "google_container_node_pool" "gitaly_nodepool" {
  depends_on = [time_sleep.wait_10_seconds]
  count = length(var.experiment_config.gitaly_instances)
  name       = "${google_container_cluster.cluster.name}-gitaly-np-${var.experiment_config.gitaly_instances[count.index].name}"
  location = var.experiment_config.benchmark_zone
  cluster    = google_container_cluster.cluster.name
  node_count = 1

  node_config {
    oauth_scopes = [
      "https://www.googleapis.com/auth/cloud-platform"
    ]

    labels = {
      workload = "gitaly"
    }

    resource_labels = {
      nodepool_name = var.experiment_config.gitaly_instances[count.index].name
    }

    machine_type = var.experiment_config.gitaly_instances[count.index].machine_type
    disk_size_gb = var.experiment_config.gitaly_instances[count.index].disk_size
    disk_type    = var.experiment_config.gitaly_instances[count.index].disk_type

    # Enable Workload Identity
    workload_metadata_config {
      mode = "GKE_METADATA"
    }

    # Shielded instance config
    shielded_instance_config {
      enable_secure_boot          = true
      enable_integrity_monitoring = true
    }

    metadata = {
      disable-legacy-endpoints = "true"
      ssh-keys       = format("gitaly_bench:%s", var.ssh_pubkey)
    }

    tags = ["gitaly"]
  }

  management {
    auto_repair  = true
    auto_upgrade = true
  }

  upgrade_settings {
    max_surge       = 1
    max_unavailable = 0
  }
}

data "google_compute_instance_group" "node_pool_ig" {
  count = length(google_container_node_pool.gitaly_nodepool)
  name = regex("([^/]+)$", google_container_node_pool.gitaly_nodepool[count.index].instance_group_urls[0])[0]
  depends_on = [google_container_cluster.cluster]
}

data "google_compute_instance" "nodes" {
  count = length(data.google_compute_instance_group.node_pool_ig)
  self_link = flatten(data.google_compute_instance_group.node_pool_ig[count.index].instances)[0]
}

