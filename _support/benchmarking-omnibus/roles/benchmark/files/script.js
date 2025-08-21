import exec from "k6/x/exec";
import {default as execution} from "k6/execution";
import http from 'k6/http';
import { check } from 'k6';

const runName = __ENV.RUN_NAME
const cloneVUs = 2
const maxVUs = 10

export const options = {
    scenarios: {
        // clone: {
        //     executor: 'constant-arrival-rate',
        //     duration: '1m',
        //     gracefulStop: '0s',
        //     timeUnit: '1m',
        //     rate: 10,
        //     preAllocatedVUs: cloneVUs,
        //     exec: "clone",
        // },
        push: {
            executor: 'constant-arrival-rate',
            duration: '30s',
            gracefulStop: '0s',
            timeUnit: '1s',
            rate: 10,
            preAllocatedVUs: Math.floor(maxVUs * 0.75),
            exec: "push",
        },
        listRepositoryTree: {
            executor: 'constant-arrival-rate',
            duration: '30s',
            gracefulStop: '0s',
            timeUnit: '1s',
            rate: 10,
            preAllocatedVUs: Math.floor(maxVUs * 0.25),
            exec: "listRepositoryTree",
        }
    },
    setupTimeout: '10m'
};

export function setup() {
    const scratchDir = `/tmp/scratch-${runName}`;
    exec.command("mkdir", ["-p", scratchDir])

    const gitlabPAT = __ENV.GITLAB_PAT
    const repositoryURL = `${__ENV.TARGET_GROUP}/gitaly.git`
    const projectName = "benchmark%2Fgitaly"

    const pushRepositories = []
    for (let i = 0; i < maxVUs; i++) {
        const vuID = i+1
        pushRepositories.push(`${scratchDir}/push-${vuID}`);
    }

    pushPrepare(pushRepositories, repositoryURL)

    // Signal to Ansible that setup is complete, in a very hacky way.
    exec.command("touch", [`${scratchDir}/setup-complete`])

    return {
        repositoryURL,
        projectName,
        scratchDir,
        pushRepositories,
        gitlabPAT
    }
}

export function clone(context) {
    const vuID = execution.vu.idInTest
    const targetDir = `${context.scratchDir}/clone-${vuID}-${Date.now()}`;
    try {
        exec.command("git", ["clone", context.repositoryURL, targetDir]);
    } catch (e) {
        console.log(e)
    }

    // TODO clean up clones
}

function pushPrepare(targetDirs, repositoryURL) {
    for (const dir of targetDirs) {
        try {
            exec.command("git", ["clone", "--depth=1", repositoryURL, dir]);
        } catch (e) {
            console.log(e)
        }
    }
}

export function push(context) {
    const vuID = execution.vu.idInTest
    const myRepo = context.pushRepositories[vuID - 1]

    const myFile = `file-${vuID}-${Date.now()}`
    exec.command("dd", ["if=/dev/urandom", `of=${myFile}`, "bs=1M", "count=1"], {
        "dir": myRepo
    })

    exec.command("git", ["add", "-A"], {
        "dir": myRepo
    })

    exec.command("git", ["commit", "-m", `Automated commit by VU ${vuID}`], {
        "dir": myRepo
    })

    const myBranch = `branch-${vuID}-${Date.now()}`
    try {
        exec.command("git", ["push", "--force", "origin", `master:${myBranch}`], {
            "dir": myRepo
        })
    } catch (e) {
        console.log(e)
    }
}

export function listRepositoryTree(context) {
    const apiURL = `${__ENV.GITLAB_API_ROOT}/projects/${context.projectName}/repository/tree`

    const res = http.get(apiURL, {
        headers: {
            'Authorization': `Bearer ${context.gitlabPAT}`,
        },
    })

    check(res, {
        'response code was 200': (res) => res.status == 200,
    });
}

export function teardown(context) {
    exec.command("rm", ["-rf", context.scratchDir]);
}
