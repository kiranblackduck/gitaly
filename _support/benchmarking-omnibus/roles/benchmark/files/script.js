import exec from "k6/x/exec";
import { default as execution } from "k6/execution";

export const options = {
  vus: 2,
  duration: "10s",
};

function prepareGitDirectory(url, vuID, repoName) {
  const repoDir = `/tmp/repos/${vuID}/${repoName}`;
  exec.command("mkdir", ["-p", repoDir]);
  exec.command("git", ["-C", repoDir, "init"]);
  exec.command("git", ["-C", repoDir, "remote", "add", "origin", url]);

  return repoDir;
}

export function setup() {
  const targetGroup = __ENV.TARGET_GROUP;

  // Each repository specified here will be cloned concurrently by each VU.
  const repositories = [
    {
      name: "gitaly",
      url: `${targetGroup}/gitaly.git`,
    },
  ];

  const vuContext = {};
  for (let i = 1; i <= options.vus; i++) {
    vuContext[i] = {
      repositories: repositories.map((repo) =>
        prepareGitDirectory(repo.url, i, repo.name),
      ),
    };
  }

  return vuContext;
}

export default async (context) => {
  const vuContext = context[execution.vu.idInTest.toString()];
  const waiters = [];

  for (let i = 0; i < vuContext.repositories.length; i++) {
    const repo = vuContext.repositories[i];
    // TODO: this will be a no-op for subsequent pulls since we're not mutating the repository.
    waiters.push(
      performAsyncWork("git", ["-C", repo, "pull", "origin", "master"]),
    );
  }

  await Promise.all(waiters);
};

async function performAsyncWork(cmd, args) {
  return new Promise((resolve) => {
    console.log(exec.command(cmd, args));
    resolve();
  });
}

export function teardown() {
  exec.command("rm", ["-rf", "/tmp/repos"]);
}
