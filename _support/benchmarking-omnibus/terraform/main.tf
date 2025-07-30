variable "gitaly_benchmarking_instance_name" {}
variable "ssh_pubkey" {}

provider "google" {
  project = local.config.project
  region  = local.config.benchmark_region
  zone    = local.config.benchmark_zone
}

resource "google_compute_instance" "omnibus" {
  for_each = { for idx, instance in local.config.omnibus_instances : instance.name => instance }

  name         = format("%s-omnibus-%s", var.gitaly_benchmarking_instance_name, each.value.name)
  machine_type = each.value.machine_type

  boot_disk {
    initialize_params {
      image = local.config.os_image
      size  = each.value.disk_size
      type  = each.value.disk_type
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

output "omnibus_internal_ips" {
  value = { for k, v in google_compute_instance.omnibus : k => v.network_interface[0].network_ip }
}

output "omnibus_ssh_ips" {
  value = { for k, v in google_compute_instance.omnibus : k => v.network_interface[0].access_config[0].nat_ip }
}

output "client_internal_ip" {
  value = google_compute_instance.client.network_interface[0].network_ip
}

output "client_ssh_ip" {
  value = google_compute_instance.client.network_interface[0].access_config[0].nat_ip
}
