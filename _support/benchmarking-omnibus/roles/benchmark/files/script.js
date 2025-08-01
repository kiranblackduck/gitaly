import exec from "k6/x/exec";
import { default as execution, vu } from "k6/execution";

const targetGroup = __ENV.TARGET_GROUP;

export const options = {
  vus: 2,
  duration: "10s",
};

function prepareGitDirectory(url, vuID, repoName) {
  const tmpDir = "/tmp" + "/samples" + "/" + vuID + "/" + repoName;
  exec.command("mkdir", ["-p", tmpDir]);
  exec.command("git", ["-C", tmpDir, "init"]);
  exec.command("git", ["-C", tmpDir, "remote", "add", "origin", url]);

  return tmpDir;
}

export function setup() {
  const vuContext = {
    1: {
      repository: prepareGitDirectory(
        targetGroup + "/gitaly3.git",
        1,
        "gitaly",
      ),
    },
    2: {
      repository: prepareGitDirectory(
        targetGroup + "/gitaly3.git",
        2,
        "gitaly",
      ),
    },
  };
  return vuContext;
}

export default async (data) => {
  // const execOne = performAsyncWork("git",["fetch","https://github.com/starship/starship"]).then(() => console.log('It fetched!'))

  console.log("*********** ID ***********");
  console.log(execution.vu.idInTest);
  console.log(data[execution.vu.idInTest.toString()]);
  console.log(data);

  const execTwo = performAsyncWork("git", [
    "-C",
    data[execution.vu.idInTest.toString()].repository,
    "pull",
    "origin",
    "master",
  ]);

  await Promise.all([execTwo]);
  // const res = await Promise.all([execOne, execTwo]);
};

async function performAsyncWork(cmd, args) {
  return new Promise((resolve, reject) => {
    exec.command(cmd, args);
    resolve();
  });
}

export function teardown() {
  exec.command("rm", ["-rf", "/tmp/samples"]);
}
