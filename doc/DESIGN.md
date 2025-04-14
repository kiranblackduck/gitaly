# Gitaly design

## Client side protocol & functional compatibility

Gitaly is a Git server that maintains protocol and functional compatibility with
open source Git. The underlying implementation within Gitaly to modify and read
Git data is flexible, as long as it maintains a contract with its clients.

## Git Architectural Characteristics and Assumptions

- **Stateful, Atomic, ACID Transactions** (“database synonymous” workload with
  regard to memory / CPU / disk IO).
- **"Process Atomic" Transactions** - requires one commit to be coordinated by
  one and only one Git process.
- **Atomic Storage** - assumes that operations of a single Git command write to
  a single storage end-point.
- **Storage channel speeds** - assumes low latency, high bandwidth storage
  access (near bus speeds).
- **ACID Isolation** - by design Git allows concurrent update access to the same
  repository as much as possible, in the area of updating Git Refs, record
  locking is necessary and implemented by Git.
- **Wide ranging burst memory / CPU / disk IO requirements** - assumes
  significant available memory headroom for operations that intensify depending
  on the content size.

### Git Characteristics That Make Horizontal Scaling Difficult

Git's fundamental behaviors are similar to relational database engines and are
difficult to horizontally scale for the same reasons that serverless database is
challenging and why serverless database cannot handle all existing relational
database workloads.

Gitaly is a layer that brings horizontal scaling and higher availability to
massively scaled Git operations through a variety of optimizations in disk
locality, caching results of intensive operations (like `git pack-objects`),
coordinating between multiple nodes, cluster synchronization and sharding.

> **Note:** While Gitaly is designed to help Git scale horizontally, Gitaly
> internal operations depend on the standard open source release of the Git
> client which it calls during Git operations. So some Gitaly limitations still
> pass through from Git. The same is true of any server system that does not
> have a layer like Gitaly - but in such cases there is no ability to provide
> any horizontal scaling support at all.

#### Git Workload Characteristics That Make Remote File Systems and Containerization of Gitaly Challenging

**IMPORTANT:** The above characteristics and assumptions combined with specific
Git workloads create challenging compute characteristics - high burst CPU
utilization, high burst memory utilization and high burst storage channel
utilization. Bursts in these compute needs are based on Git usage patterns - how
much content, how dense (e.g. binaries) and how often.

These workload characteristics are not fundamentally predictable across the
portfolio of source code that a given GitLab server may need to store. Large
monorepos might exist at companies with few employees. Binaries storage - while
not considered an ideal file type for Git file systems - is common in some
industry segments or project types. This means that architecting a GitLab
instance with built-in Git headroom limitations causes unexpected limitations of
specific Git usage patterns of the people using the instance.

These are some of the most challenging Git workloads for Git:

- Large scale, busy monorepos (commit volume is high and packs for full clones
  are very large).
- High commit volume on a single repository (commit volume is high, packs for
  full clones are very frequent).
- Binaries stored in the Git object database. (In GitLab Git LFS can be
  redirected to PaaS storage).
- Full history cloning - due to packfile creation requirements.

The above workload factors compound together when a given workload has more than one characteristic.

#### Affects of shelling out to Git on Horizontal Compute Architecture

- The memory burstiness profile of Git makes it (and therefore Gitaly) very
  challenging to reliably containerize because container systems have very
strong memory limits. Exceeding these limits causes significant operational
instability and/or termination by the container running system.
- The disk IO burstiness profile of Git makes it (and therefore Gitaly) very
  challenging to use remote file systems with reliability and integrity (e.g.
NFS - including PaaS versions). This was, in fact, the first design reason for
Gitaly - to avoid having the Git binary operate on remote storage.
- The CPU burstiness profile of Git (and therefore Gitaly) also makes it
  challenging to reliably containerize.

These are the challenges that imply an application layer is needed to help Git
scale horizontally in any scaled implementation - not just GitLab. GitLab has
built this layer and continues to chip away (iterate) against all of the above
challenges in this innovative layer.

## References

- [GitHub diff pages](http://githubengineering.com/how-we-made-diff-pages-3x-faster/)
- [Bitbucket adaptive throttling](https://developer.atlassian.com/blog/2016/12/bitbucket-adaptive-throttling/)
- [Bitbucket caches](https://developer.atlassian.com/blog/2016/12/bitbucket-caches/)
- [GitHub Dgit (later Spokes)](http://githubengineering.com/introducing-dgit/)
- [GitHub Spokes (former Dgit)](http://githubengineering.com/building-resilience-in-spokes/)
- [Git Ketch](https://dev.eclipse.org/mhonarc/lists/jgit-dev/msg03073.html)
- [Lots of thinking in issue 2](https://gitlab.com/gitlab-org/gitaly/issues/2)
- [Git Pack Protocol Reference](https://github.com/git/git/blob/master/Documentation/technical/pack-protocol.txt)
- [Git Transfer Protocol internals](https://git-scm.com/book/en/v2/Git-Internals-Transfer-Protocols)
- [E3 Elastic Experiment Executor](https://bitbucket.org/atlassian/elastic-experiment-executor)
