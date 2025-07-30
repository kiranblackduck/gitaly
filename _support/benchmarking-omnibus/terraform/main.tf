variable "gitaly_benchmarking_instance_name" {}
variable "ssh_pubkey" {}

provider "google" {
  project = local.config.project
  region  = local.config.benchmark_region
  zone    = local.config.benchmark_zone
}

resource "google_compute_instance" "omnibus" {
  name         = format("%s-omnibus", var.gitaly_benchmarking_instance_name)
  machine_type = local.config.omnibus_machine_type

  boot_disk {
    initialize_params {
      image = local.config.os_image
      size  = local.config.omnibus_disk_size
      type  = local.config.omnibus_disk_type
    }
  }

  network_interface {
    network    = "default"
    subnetwork = "default"
    access_config {}
  }

  metadata = {
    ssh-keys = format("gitaly_bench:%s", var.ssh_pubkey)
  }
}

resource "google_compute_instance" "client" {
  name         = format("%s-client", var.gitaly_benchmarking_instance_name)
  machine_type = local.config.client_machine_type

  boot_disk {
    initialize_params {
      image = local.config.os_image
      size  = local.config.client_disk_size
    }
  }

  network_interface {
    subnetwork = "default"
    access_config {}
  }

  metadata = {
    ssh-keys = format("gitaly_bench:%s", var.ssh_pubkey)
  }
}

output "omnibus_internal_ip" {
  value = google_compute_instance.omnibus.network_interface[0].network_ip
}

output "omnibus_ssh_ip" {
  value = google_compute_instance.omnibus.network_interface[0].access_config[0].nat_ip
}

output "client_internal_ip" {
  value = google_compute_instance.client.network_interface[0].network_ip
}

output "client_ssh_ip" {
  value = google_compute_instance.client.network_interface[0].access_config[0].nat_ip
}
