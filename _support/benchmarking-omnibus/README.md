# Gitaly Benchmarking Tool

## What is this?

An Ansible script for running arbitrary benchmarks against Gitaly running via Omnibus GitLab.

## Steps for use

### 1. Setup your environment

1. Ensure that [`gcloud`](https://cloud.google.com/sdk/docs/install) is installed and available on your path.
1. Ensure that `python` and `terraform` are installed, or use [`asdf`](https://asdf-vm.com/guide/getting-started.html) to install them (recommended).
1. Create a new Python virtualenv: `python3 -m venv env`
1. Activate the virtualenv: `source env/bin/activate`
1. Install Ansible: `python3 -m pip install -r requirements.txt`
1. Make a copy of the config file to set your GCP project ID. You can also customise the machine types and
   test repositories: `cp config-infrastructure.yml.example config-infrastructure.yml`

### 2. Create instance

```shell
./create-benchmark-instance
```

This will create an Omnibus node and a small client node to send requests to
GitLab. This will prompt for the GitLab version to be installed, instance name,
and public SSH key to use for connections.

Use the `gitaly_bench` user to SSH into the instance if desired:

```shell
ssh gitaly_bench@<INSTANCE_ADDRESS>
```

### 3. Configure instance

```shell
./configure-benchmark-instance
```

Install GitLab via the Omnibus package, install profiling tools, and seed the
GitLab instance with the list of repositories configured in `config-infrastructure.yml`.

Note that repositories are added via the GitLab Import API from a Git remote, so
be aware when choosing particularly large repositories as they can be time-consuming
to import.

### 4. Run benchmarks

```shell
./run-benchmarks
```

Run the k6 scenarios specified in `roles/benchmark/files/script.js`. Gitaly will
be profiled by executing the `roles/omnibus/files/profile-gitaly.sh` script.

The benchmarks can be customised by editing `script.js` and re-running
`./run-benchmarks` to copy the script and execute the scenarios.

The profiling can be customised by editing `profile-gitaly.sh` and re-running
`./configure-benchmark-instance` to propagate the script to all target instances.

```shell
./run-benchmarks --extra-vars "profile=false"
```

On completion a tarball of the benchmark output will be written to
`results/benchmark-<GITLAB_VERSION>-<BENCH_TIMESTAMP>.tar.gz`. This will
have a directory for each host being benchmarked (named after what was specified
in `config-infrastructure.yml`) containing logs and profiling output.

### 5. Destroy instance

```shell
./destroy-benchmark-instance
```

All nodes will be destroyed. As GCP will frequently reuse public IP addresses,
the addresses of the now destroyed instances are automatically removed from
your `~/.ssh/known_hosts` file to prevent connection failures on future runs.
