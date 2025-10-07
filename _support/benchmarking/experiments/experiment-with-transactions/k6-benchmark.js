import { Client, Stream, StatusOK } from 'k6/net/grpc'
import encoding from 'k6/encoding'
import { check } from 'k6'
import exec from 'k6/x/exec'

// Consume the environment variables we set in the Ansible task.
const gitalyAddress = __ENV.GITALY_ADDRESS
const gitalyProtoDir = __ENV.GITALY_PROTO_DIR
const runName = __ENV.RUN_NAME
const workloadDuration = __ENV.WORKLOAD_DURATION


// optionsStatic returns a test scenario where constant load is offered to Gitaly
const optionsStatic = () => {
  const SCENARIO_DEFAULTS = {
    executor: 'constant-arrival-rate',
    duration: workloadDuration,
    timeUnit: '1s',
    gracefulStop: '0s',
    preAllocatedVUs: 40
  }

  const READ_DEFAULTS = { ...SCENARIO_DEFAULTS, rate: 200 }
  const WRITE_DEFAULTS = { ...SCENARIO_DEFAULTS, rate: 50 }
  const HEAVY_DEFAULTS = { ...SCENARIO_DEFAULTS, rate: 10 }

  return {
    scenarios: {
      // RPC hot paths (read operations)
      findCommit: { ...READ_DEFAULTS, exec: 'findCommit' },
      getBlobs: { ...READ_DEFAULTS, exec: 'getBlobs' },
      getTreeEntries: { ...READ_DEFAULTS, exec: 'getTreeEntries' },
      treeEntry: { ...READ_DEFAULTS, exec: 'treeEntry' },
      listCommitsByOid: { ...READ_DEFAULTS, exec: 'listCommitsByOid' },

      // Clone/fetch operations
      cloneRepository: { ...HEAVY_DEFAULTS, exec: 'cloneRepository' },
      fetchIntoRepository: { ...HEAVY_DEFAULTS, exec: 'fetchIntoRepository' },

      // Push/write operations (small)
      writeAndDeleteRefs: { ...WRITE_DEFAULTS, exec: 'writeAndDeleteRefs' },
      pushSmallChanges: { ...WRITE_DEFAULTS, exec: 'pushSmallChanges' },

      // Push/write operations (large)
      pushLargeChanges: { ...HEAVY_DEFAULTS, exec: 'pushLargeChanges' },

      // GC/pack operations
      garbageCollect: { ...HEAVY_DEFAULTS, exec: 'garbageCollect' },
      repackRepository: { ...HEAVY_DEFAULTS, exec: 'repackRepository' },

      // Repository create/delete
      createRepository: { ...WRITE_DEFAULTS, exec: 'createRepository' },
      removeRepository: { ...WRITE_DEFAULTS, exec: 'removeRepository' },

      // Mixed read/write workload
      mixedReadWrite: { ...WRITE_DEFAULTS, exec: 'mixedReadWrite' }
    },
    setupTimeout: '10m'
  }
}

// optionsRamping returns a test scenario where a ramping workload is offered to Gitaly
const optionsRamping = () => {
  const SCENARIO_DEFAULTS = {
    executor: 'ramping-arrival-rate',
    timeUnit: '1s',
    preAllocatedVUs: 40
  }

  const stages_read = [{target: 50, duration: '20s'}, {target: 100, duration: '10s'}, {target: 200, duration: '20s'}, {target: 50, duration: '10s'}]
  const stages_write = [{target: 25, duration: '20s'}, {target: 50, duration: '10s'}, {target: 100, duration: '20s'}, {target: 25, duration: '10s'}]
  const stages_heavy = [{target: 5, duration: '30s'}, {target: 10, duration: '20s'}, {target: 15, duration: '30s'}, {target: 5, duration: '20s'}]

  return {
    scenarios: {
      // RPC hot paths (read operations)
      findCommit: {
        ...SCENARIO_DEFAULTS,
        stages: stages_read,
        exec: 'findCommit'
      },
      getBlobs: {
        ...SCENARIO_DEFAULTS,
        stages: stages_read,
        exec: 'getBlobs'
      },
      getTreeEntries: {
        ...SCENARIO_DEFAULTS,
        stages: stages_read,
        exec: 'getTreeEntries'
      },
      treeEntry: {
        ...SCENARIO_DEFAULTS,
        stages: stages_read,
        exec: 'treeEntry'
      },
      listCommitsByOid: {
        ...SCENARIO_DEFAULTS,
        stages: stages_read,
        exec: 'listCommitsByOid'
      },

      // Clone/fetch operations
      cloneRepository: {
        ...SCENARIO_DEFAULTS,
        stages: stages_heavy,
        exec: 'cloneRepository'
      },
      fetchIntoRepository: {
        ...SCENARIO_DEFAULTS,
        stages: stages_heavy,
        exec: 'fetchIntoRepository'
      },

      // Push/write operations
      writeAndDeleteRefs: {
        ...SCENARIO_DEFAULTS,
        stages: stages_write,
        exec: 'writeAndDeleteRefs'
      },
      pushSmallChanges: {
        ...SCENARIO_DEFAULTS,
        stages: stages_write,
        exec: 'pushSmallChanges'
      },
      pushLargeChanges: {
        ...SCENARIO_DEFAULTS,
        stages: stages_heavy,
        exec: 'pushLargeChanges'
      },

      // GC/pack operations
      garbageCollect: {
        ...SCENARIO_DEFAULTS,
        stages: stages_heavy,
        exec: 'garbageCollect'
      },
      repackRepository: {
        ...SCENARIO_DEFAULTS,
        stages: stages_heavy,
        exec: 'repackRepository'
      },

      // Repository create/delete
      createRepository: {
        ...SCENARIO_DEFAULTS,
        stages: stages_write,
        exec: 'createRepository'
      },
      removeRepository: {
        ...SCENARIO_DEFAULTS,
        stages: stages_write,
        exec: 'removeRepository'
      },

      // Mixed read/write workload
      mixedReadWrite: {
        ...SCENARIO_DEFAULTS,
        stages: stages_write,
        exec: 'mixedReadWrite'
      }
    },
    setupTimeout: '10m'
  }

}

export const options = optionsRamping()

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
client.load([gitalyProtoDir], 'commit.proto', 'blob.proto', 'ref.proto', 'repository.proto', 'remote.proto', 'cleanup.proto')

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

export function getTreeEntries () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();
  const req = {
    repository: testRepo.repository,
    revision: encoding.b64encode(testRepo.commit),
    path: encoding.b64encode(testRepo.directory)
  }

  const stream = new Stream(client, 'gitaly.CommitService/GetTreeEntries')
  stream.on('data', data => {
    check(data, {
      'GetTreeEntries - entries present in response': r => r && r.entries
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

export function treeEntry () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();
  const req = {
    repository: testRepo.repository,
    revision: encoding.b64encode(testRepo.ref),
    path: encoding.b64encode(testRepo.file)
  }

  const stream = new Stream(client, 'gitaly.CommitService/TreeEntry')
  stream.on('data', data => {
    check(data, {
      'TreeEntry - data present in response': r => r && r.data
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

export function listCommitsByOid () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();
  const req = {
    repository: testRepo.repository,
    oid: [testRepo.commit]
  }

  const stream = new Stream(client, 'gitaly.CommitService/ListCommitsByOid')
  stream.on('data', data => {
    check(data, {
      'ListCommitsByOid - commits present in response': r => r && r.commits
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

export function writeAndDeleteRefs () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();
  const generatedRef = 'refs/test/' + generateRandom()

  const writeRefReq = {
    repository: testRepo.repository,
    ref: encoding.b64encode(generatedRef),
    revision: encoding.b64encode(testRepo.commit)
  }

  const writeRefRes = client.invoke('gitaly.RepositoryService/WriteRef', writeRefReq)
  check(writeRefRes, {
    'WriteRef - StatusOK': r => r && r.status === StatusOK
  })

  const deleteRefsReq = {
    repository: testRepo.repository,
    refs: [encoding.b64encode(generatedRef)]
  }

  const deleteRefsRes = client.invoke('gitaly.RefService/DeleteRefs', deleteRefsReq)
  check(deleteRefsRes, {
    'DeleteRefs - StatusOK': r => r && r.status === StatusOK
  })

  client.close()
}

// Clone/fetch operations
export function cloneRepository () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();
  const clonedRepoName = `cloned-${generateRandom()}`
  const req = {
    repository: {
      storageName: 'default',
      relativePath: clonedRepoName,
      glRepository: clonedRepoName,
      glProjectPath: `benchmark/${clonedRepoName}`,
    },
    url: `https://gitlab.com/${testRepo.repository.relativePath}.git`,
  }

  const res = client.invoke('gitaly.RepositoryService/CreateRepositoryFromURL', req)
  check(res, {
    'CloneRepository - StatusOK': r => r && r.status === StatusOK
  })

  // Clean up the cloned repository
  if (res.status === StatusOK) {
    const removeReq = {
      repository: {
        storageName: 'default',
        relativePath: clonedRepoName,
        glRepository: clonedRepoName,
        glProjectPath: `benchmark/${clonedRepoName}`,
      }
    }
    client.invoke('gitaly.RepositoryService/RemoveRepository', removeReq)
  }

  client.close()
}

export function fetchIntoRepository () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();
  const req = {
    repository: testRepo.repository,
    remote_params: {
      url: `https://gitlab.com/${testRepo.repository.relativePath}.git`,
    },
    timeout: 300
  }

  const res = client.invoke('gitaly.RepositoryService/FetchRemote', req)
  check(res, {
    'FetchIntoRepository - StatusOK': r => r && r.status === StatusOK
  })

  client.close()
}

// Push/write operations (small changes)
export function pushSmallChanges () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();
  const branchName = `small-change-${generateRandom()}`
  const refName = `refs/heads/${branchName}`

  // Create a small change by writing a new ref
  const writeRefReq = {
    repository: testRepo.repository,
    ref: encoding.b64encode(refName),
    revision: encoding.b64encode(testRepo.commit)
  }

  const writeRefRes = client.invoke('gitaly.RepositoryService/WriteRef', writeRefReq)
  check(writeRefRes, {
    'PushSmallChanges - WriteRef StatusOK': r => r && r.status === StatusOK
  })

  // Simulate push by updating the ref
  const updateRefReq = {
    repository: testRepo.repository,
    ref: encoding.b64encode(refName),
    revision: encoding.b64encode(testRepo.commit),
    old_revision: encoding.b64encode('0000000000000000000000000000000000000000')
  }

  const updateRefRes = client.invoke('gitaly.RepositoryService/WriteRef', updateRefReq)
  check(updateRefRes, {
    'PushSmallChanges - UpdateRef StatusOK': r => r && r.status === StatusOK
  })

  // Clean up
  const deleteRefsReq = {
    repository: testRepo.repository,
    refs: [encoding.b64encode(refName)]
  }
  client.invoke('gitaly.RefService/DeleteRefs', deleteRefsReq)

  client.close()
}

// Push/write operations (large changes)
export function pushLargeChanges () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();
  const branchName = `large-change-${generateRandom()}`

  // Simulate large push by creating multiple refs
  const refs = []
  for (let i = 0; i < 10; i++) {
    const refName = `refs/heads/${branchName}-${i}`
    refs.push(refName)

    const writeRefReq = {
      repository: testRepo.repository,
      ref: encoding.b64encode(refName),
      revision: encoding.b64encode(testRepo.commit)
    }

    const writeRefRes = client.invoke('gitaly.RepositoryService/WriteRef', writeRefReq)
    check(writeRefRes, {
      [`PushLargeChanges - WriteRef ${i} StatusOK`]: r => r && r.status === StatusOK
    })
  }

  // Clean up all refs
  const deleteRefsReq = {
    repository: testRepo.repository,
    refs: refs.map(ref => encoding.b64encode(ref))
  }
  client.invoke('gitaly.RefService/DeleteRefs', deleteRefsReq)

  client.close()
}

// GC/pack operations
export function garbageCollect () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();
  const req = {
    repository: testRepo.repository,
    strategy: 1 // STRATEGY_HEURISTICAL
  }

  const res = client.invoke('gitaly.RepositoryService/OptimizeRepository', req)
  check(res, {
    'GarbageCollect - StatusOK': r => r && r.status === StatusOK
  })

  client.close()
}

export function repackRepository () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();
  const req = {
    repository: testRepo.repository,
    strategy: 2 // STRATEGY_EAGER for full repack
  }

  const res = client.invoke('gitaly.RepositoryService/OptimizeRepository', req)
  check(res, {
    'RepackRepository - StatusOK': r => r && r.status === StatusOK
  })

  client.close()
}

// Repository create/delete operations
export function createRepository () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const repoName = `test-repo-${generateRandom()}`
  const req = {
    repository: {
      storageName: 'default',
      relativePath: repoName,
      glRepository: repoName,
      glProjectPath: `benchmark/${repoName}`,
    }
  }

  const res = client.invoke('gitaly.RepositoryService/CreateRepository', req)
  check(res, {
    'CreateRepository - StatusOK': r => r && r.status === StatusOK
  })

  // Store repo name for cleanup in removeRepository
  if (res.status === StatusOK) {
    // Clean up immediately to avoid accumulating test repositories
    const removeReq = {
      repository: req.repository
    }
    client.invoke('gitaly.RepositoryService/RemoveRepository', removeReq)
  }

  client.close()
}

export function removeRepository () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  // Create a temporary repository first, then remove it
  const repoName = `temp-repo-${generateRandom()}`
  const repository = {
    storageName: 'default',
    relativePath: repoName,
    glRepository: repoName,
    glProjectPath: `benchmark/${repoName}`,
  }

  // Create repository
  const createReq = { repository }
  const createRes = client.invoke('gitaly.RepositoryService/CreateRepository', createReq)

  if (createRes.status === StatusOK) {
    // Remove repository
    const removeReq = { repository }
    const removeRes = client.invoke('gitaly.RepositoryService/RemoveRepository', removeReq)
    check(removeRes, {
      'RemoveRepository - StatusOK': r => r && r.status === StatusOK
    })
  }

  client.close()
}

// Mixed read/write workload
export function mixedReadWrite () {
  client.connect(gitalyAddress, {
    plaintext: true
  })

  const testRepo = selectTestRepo();

  // Perform a mix of read and write operations
  const operations = [
    () => {
      // Read operation: FindCommit
      const req = {
        repository: testRepo.repository,
        revision: encoding.b64encode(testRepo.commit)
      }
      const res = client.invoke('gitaly.CommitService/FindCommit', req)
      return res.status === StatusOK
    },
    () => {
      // Write operation: Create and delete ref
      const refName = `refs/mixed/${generateRandom()}`
      const writeReq = {
        repository: testRepo.repository,
        ref: encoding.b64encode(refName),
        revision: encoding.b64encode(testRepo.commit)
      }
      const writeRes = client.invoke('gitaly.RepositoryService/WriteRef', writeReq)

      if (writeRes.status === StatusOK) {
        const deleteReq = {
          repository: testRepo.repository,
          refs: [encoding.b64encode(refName)]
        }
        client.invoke('gitaly.RefService/DeleteRefs', deleteReq)
      }
      return writeRes.status === StatusOK
    },
    () => {
      // Read operation: GetTreeEntries
      const req = {
        repository: testRepo.repository,
        revision: encoding.b64encode(testRepo.commit),
        path: encoding.b64encode(testRepo.directory)
      }
      const stream = new Stream(client, 'gitaly.CommitService/GetTreeEntries')
      let success = false
      stream.on('data', data => {
        success = data && data.entries
      })
      stream.write(req)
      return success
    }
  ]

  // Randomly select and execute an operation
  const operation = operations[Math.floor(Math.random() * operations.length)]
  const success = operation()

  check({ success }, {
    'MixedReadWrite - Operation Success': r => r.success
  })

  client.close()
}
