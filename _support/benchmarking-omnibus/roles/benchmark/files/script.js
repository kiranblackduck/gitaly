import exec from "k6/x/exec";
import {default as execution} from "k6/execution";

const cloneVUs = 2
const pushVUs = 10
const maxVUs = 30

export const options = {
    scenarios: {
        clone: {
            executor: 'constant-arrival-rate',
            duration: '1m',
            gracefulStop: '0s',
            timeUnit: '1m',
            rate: 10,
            preAllocatedVUs: cloneVUs,
            maxVUs: maxVUs/2,
            exec: "clone",
        },
        push: {
            executor: 'constant-arrival-rate',
            duration: '1m',
            gracefulStop: '0s',
            timeUnit: '1s',
            rate: 1,
            preAllocatedVUs: pushVUs,
            maxVUs: maxVUs/2,
            exec: "push",
        }
    },
    setupTimeout: '10m'
};

export function setup() {
    const scratchDir = `/tmp/scratch-${Date.now()}`;
    exec.command("mkdir", ["-p", scratchDir])

    const repositoryURL = `${__ENV.TARGET_GROUP}/gitaly.git`

    const pushRepositories = []
    for (let i = 0; i < maxVUs; i++) {
        const vuID = i+1
        pushRepositories.push(`${scratchDir}/push-${vuID}`);
    }

    pushPrepare(pushRepositories, repositoryURL)

    return {
        repositoryURL,
        scratchDir,
        pushRepositories,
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

export function teardown(context) {
    // exec.command("rm", ["-rf", context.scratchDir]);
}
