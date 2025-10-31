import { Client, Stream, StatusOK } from 'k6/net/grpc'
import encoding from 'k6/encoding'
import { check } from 'k6'
import exec from 'k6/x/exec'

// Consume the environment variables we set in the Ansible task.
const gitalyAddress = __ENV.GITALY_ADDRESS
const gitalyProtoDir = __ENV.GITALY_PROTO_DIR
const runName = __ENV.RUN_NAME
const workloadDuration = __ENV.WORKLOAD_DURATION

const optionsStatic = () => {
    const SCENARIO_DEFAULTS = {
        executor: 'constant-arrival-rate',
        duration: workloadDuration,
        timeUnit: '1s',
        gracefulStop: '0s',
        preAllocatedVUs: 1000
    }

    const stages_read = [{target: 250, duration: '60s'}, {target: 500, duration: '60s'}, {target: 1000, duration: '90s'}, {target: 250, duration: '90s'}]
    const stages_write = [{target: 3, duration: '60s'}, {target: 6, duration: '60s'}, {target: 10, duration: '90s'}, {target: 3, duration: '90s'}]

    return {
        scenarios: {
            findCommit: {...SCENARIO_DEFAULTS, stages: stages_read, exec: 'findCommit', tags: { rpc: 'FindCommit' } },
            getBlobs: { ...SCENARIO_DEFAULTS, stages: stages_read, exec: 'getBlobs', tags: { rpc: 'GetBlobs' }, },
            listRefs: { ...SCENARIO_DEFAULTS, stages: stages_read, exec: 'listRefs', tags: { rpc: 'ListRefs' } },
            deleteRefs: { ...SCENARIO_DEFAULTS, stages: stages_write, exec: 'deleteRefs', tags: { rpc: 'DeleteRefs' } },
        },
        setupTimeout: '15m'
    }
}

export const options = optionsStatic()

const repos = JSON.parse(open("/opt/benchmark-gitaly/repositories.json"));

const selectTestRepo = () => {
    const active = repos.filter(r => r.include_in_test);

    const repo = active[Math.floor(Math.random() * active.length)];

    return {
        repository: {
            storageName: 'default',
            relativePath: `${repo.name}`,
            glRepository: repo.name,                // irrelevant but mandatory
            glProjectPath: `foo/bar/${repo.name}`,  // irrelevant but mandatory
        },

        commit: repo.testdata.commits[Math.floor(Math.random() * repo.testdata.commits.length)],
        ref: repo.testdata.refs[Math.floor(Math.random() * repo.testdata.refs.length)],
        file: repo.testdata.files[Math.floor(Math.random() * repo.testdata.files.length)],
        directory: repo.testdata.directories[Math.floor(Math.random() * repo.testdata.directories.length)],
    }
}


const generateRandom = () => Math.random().toString(36).substring(2, 15) + Math.random().toString(23).substring(2, 5)

export function setup () {
    const setupCompletionSentinel = `/tmp/${runName}-setup-complete`
    // Signal to Ansible that setup is complete, in a very hacky way.
    exec.command('touch', [setupCompletionSentinel])

    return {
        setupCompletionSentinel
    }
}

export function teardown (context) {
    exec.command('rm', [context.setupCompletionSentinel])
}

const client = new Client()
// k6 provides no easy way to list directory contents.
client.load([gitalyProtoDir], 'commit.proto', 'blob.proto', 'ref.proto', 'repository.proto')

export function findCommit () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();
  const req = {
    repository: testRepo.repository,
    revision: encoding.b64encode(testRepo.commit)
  }

  const res = client.invoke('gitaly.CommitService/FindCommit', req)
  check(res, {
    'FindCommit - StatusOK': r => r && r.status === StatusOK
  })

  client.close()
}

export function getBlobs () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();
  const req = {
    repository: testRepo.repository,
    revision_paths: [
      {
        revision: testRepo.commit,
        path: encoding.b64encode(testRepo.file)
      }
    ],
    limit: -1
  }

  const stream = new Stream(client, 'gitaly.BlobService/GetBlobs')
  stream.on('data', data => {
    check(data, {
      'GetBlobs - data present in response': r => r && r.data
    })
  })

  stream.on('end', function () {
    client.close()
  })

  stream.on('error', function(err) {
    console.error(err)
  })

  stream.write(req)
}

export function listRefs () {
    client.connect(gitalyAddress, {
        plaintext: true
    })

    const testRepo = selectTestRepo();
    const req = {
        repository: testRepo.repository,
        patterns: [ encoding.b64encode("refs/heads/*") ],
        pagination_params: {
            limit: 20,
        },
    }

    const stream = new Stream(client, 'gitaly.RefService/ListRefs')
    stream.on('data', data => {
        check(data, {
            'ListRefs - references present in response': r => r && r.references
        })
    })

    stream.on('end', function () {
        client.close()
    })

    stream.on('error', function(err) {
        console.error(err)
    })

    stream.write(req)
}

export function deleteRefs () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();

  const refNum = Math.floor(Math.random() * 1000) + 1;
  const refToDelete = `refs/heads/zzz-${refNum}`;

  // Delete the ref using DeleteRefs
  const deleteRefsReq = {
    repository: testRepo.repository,
    refs: [encoding.b64encode(refToDelete)]
  }

  const deleteRefsRes = client.invoke('gitaly.RefService/DeleteRefs', deleteRefsReq)
  check(deleteRefsRes, {
    'DeleteRefs - StatusOK': r => r && r.status === StatusOK,
  })

  const writeRefReq = {
    repository: testRepo.repository,
    ref: encoding.b64encode(refToDelete),
    revision: encoding.b64encode(testRepo.commit)
  }

  const writeRefRes = client.invoke('gitaly.RepositoryService/WriteRef', writeRefReq)
  check(writeRefRes, {
    'WriteRefs - recreate StatusOK': r => r && r.status === StatusOK
  })
}
