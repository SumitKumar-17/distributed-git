# References

Format: a short key used in `halyard.md`, a BibTeX-like record, the URL, and how we read it. All web sources were accessed in 2026-12 (retrieved 2026-12-23). Reading modes: **read** = raw text of the document was inspected (PDF text or page text); **digest** = fetched through a tool that returned a summary of the page; **snippet** = only a search-result description was seen and the item is therefore not cited as evidence in the paper (listed at the end for completeness). Items we could not verify are not listed as references. Bibliographic fields recalled from memory and not confirmed in the text we read are marked "unverified field".

## Article under study

```bibtex
@online{Cursor,
  author  = {Vicent Mart{\'i}},
  title   = {Git at any scale},
  organization = {Cursor},
  date    = {2026-08-18},
  url     = {https://cursor.com/blog/git-at-any-scale},
  note    = {Accessed 2026-12. Read via digest; interactive figures and charts were read directly in a browser by the project (see docs/research-notes.md).}
}
```

## Git hosting systems

```bibtex
@online{GitHub2016a,
  author  = {Patrick Reynolds},
  title   = {Introducing DGit},
  organization = {GitHub Engineering},
  date    = {2016-04-05},
  url     = {https://blog.github.com/engineering/architecture-optimization/introducing-dgit/},
  note    = {Accessed 2026-12. Digest. Canonical link github.blog/news-insights/the-library/introducing-dgit/ redirects here.}
}
@online{GitHub2016b,
  author  = {Patrick Reynolds},
  title   = {Building resilience in Spokes},
  organization = {GitHub Engineering},
  date    = {2016-09-07},
  url     = {https://blog.github.com/engineering/infrastructure/building-resilience-in-spokes/},
  note    = {Accessed 2026-12. Digest.}
}
@online{GitHub2026a,
  author  = {Eleanor White and Victoria Dye},
  title   = {The bridge to agent-scale Git infrastructure},
  organization = {GitHub Engineering},
  date    = {2026-10-21},
  url     = {https://blog.github.com/engineering/architecture-optimization/the-bridge-to-agent-scale-git-infrastructure/},
  note    = {Accessed 2026-12. Digest. Throughput claims are internal tests without published methodology.}
}
@online{GitHub2026b,
  author  = {Karthik Raman and Brian Celenza},
  title   = {Inside GitHub's new Git storage architecture},
  organization = {GitHub Engineering},
  date    = {2026-11-05},
  url     = {https://blog.github.com/engineering/architecture-optimization/inside-githubs-new-git-storage-architecture/},
  note    = {Accessed 2026-12. Digest. Describes Ref-CAS, Azure Blob Storage, compaction nodes. Figures are internal tests.}
}
@online{GitLabPraefect,
  title   = {Gitaly Cluster (Praefect)},
  organization = {GitLab Documentation},
  url     = {https://docs.gitlab.com/administration/gitaly/praefect/},
  note    = {Accessed 2026-12. Digest.}
}
@online{GitLabEpic1189,
  title   = {Gitaly Cluster: strong consistency (epic 1189)},
  organization = {GitLab},
  url     = {https://gitlab.com/groups/gitlab-org/-/epics/1189},
  note    = {Accessed 2026-12. Digest.}
}
@online{MSVSTS2017,
  title   = {Optimizing Git beyond GVFS},
  organization = {Microsoft DevOps Blog},
  date    = {2017-05},
  url     = {https://devblogs.microsoft.com/devops/optimizing-git-beyond-gvfs},
  note    = {Accessed 2026-12. Digest. Only states that VSTS can store repositories in Azure blob storage via libgit2 custom drivers. Author not shown in the digest.}
}
@online{MSScale,
  author  = {Saeed Noursalehi},
  title   = {Technical Scale Challenges with Git},
  organization = {Microsoft Learn, Azure DevOps Server and TFS},
  url     = {https://learn.microsoft.com/en-us/previous-versions/azure/devops/all/git/technical-scale-challenges?view=tfs-2017},
  note    = {Accessed 2026-12. Read (page text).}
}
@online{JGitDHTReadme,
  title   = {org.eclipse.jgit.storage.dht README (stable-1.0)},
  organization = {Gerrit Code Review, JGit repository},
  url     = {https://gerrit.googlesource.com/jgit/+/refs/heads/stable-1.0/org.eclipse.jgit.storage.dht/README},
  note    = {Accessed 2026-12. Digest.}
}
@online{JGitDev2012,
  author  = {Chris Aniszczyk (reply quoting Shawn Pearce and Matthias Sohn)},
  title   = {Re: [jgit-dev] Dropping storage.dht package},
  organization = {Eclipse jgit-dev mailing list},
  date    = {2012-08-14},
  url     = {https://www.eclipse.org/lists/jgit-dev/msg01767.html},
  note    = {Accessed 2026-12. Digest.}
}
@online{GerritDev,
  title   = {Gerrit Code Review: Design (developer documentation)},
  url     = {https://gerrit-review.googlesource.com/Documentation/dev-design.html},
  note    = {Accessed 2026-12. Digest.}
}
@online{Reftable,
  title   = {reftable: binary format for storing references (Git documentation)},
  organization = {git-scm.com},
  url     = {https://git-scm.com/docs/reftable},
  note    = {Accessed 2026-12. Digest. The page does not name a designer; none is attributed.}
}
@online{BitbucketMesh,
  title   = {Bitbucket Mesh (Bitbucket Data Center 11.0)},
  organization = {Atlassian},
  url     = {https://confluence.atlassian.com/bitbucketserver/bitbucket-mesh-1128304358.html},
  note    = {Accessed 2026-12. Digest. Page last modified 2024-06-21 per the page.}
}
@online{Sapling2022,
  author  = {Durham Goode and Michael Bolin},
  title   = {Sapling: Source control that's user-friendly and scalable},
  organization = {Meta Engineering},
  date    = {2022-11-15},
  url     = {https://engineering.fb.com/2022/11/15/open-source/sapling-source-control-scalable/},
  note    = {Accessed 2026-12. Digest. Title recalled from the URL; the digest did not report the title (unverified field).}
}
@online{Mononoke,
  title   = {Mononoke (eden/mononoke README)},
  organization = {Sapling repository, Meta},
  url     = {https://github.com/facebook/sapling/tree/main/eden/mononoke},
  note    = {Accessed 2026-12. Digest.}
}
@online{EdenFS,
  title   = {EdenFS overview (eden/fs/docs/Overview.md)},
  organization = {Sapling repository, Meta},
  url     = {https://github.com/facebook/sapling/blob/main/eden/fs/docs/Overview.md},
  note    = {Accessed 2026-12. Digest.}
}
@online{Netlify,
  author  = {Philippe Serhal},
  title   = {How we built Git storage for millions},
  organization = {Netlify},
  url     = {https://www.netlify.com/blog/how-we-built-git-storage-for-millions},
  note    = {Accessed 2026-12. Digest. Page metadata shows an update date of 2026-12-23 and no original publication date. Title recalled from the URL slug (unverified field).}
}
```

Perforce: the Helix Core replication page we opened held only a one-line definition (digest, https://help.perforce.com/helix-core/server-apps/p4sag/current/Content/P4SAG/replication.html). The commit-edge description in `related-work.md` comes from a search digest of the administrator guide, so no Perforce document is listed as a citable reference.

## Object storage and table formats

```bibtex
@online{AWSS3Guide,
  title   = {What is Amazon S3? (data consistency model)},
  organization = {Amazon Web Services, S3 User Guide},
  url     = {https://docs.aws.amazon.com/AmazonS3/latest/userguide/Welcome.html},
  note    = {Accessed 2026-12. Read (page text).}
}
@online{AWSCondWrites,
  title   = {How to prevent object overwrites with conditional writes},
  organization = {Amazon Web Services, S3 User Guide},
  url     = {https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html},
  note    = {Accessed 2026-12. Read (page text).}
}
@online{AWS2024a,
  title   = {Amazon S3 now supports conditional writes},
  organization = {Amazon Web Services, What's New},
  date    = {2024-08-20},
  url     = {https://aws.amazon.com/about-aws/whats-new/2024/08/amazon-s3-conditional-writes/},
  note    = {Accessed 2026-12. Digest.}
}
@online{AWS2024b,
  title   = {Amazon S3 adds If-Match conditional writes (What's New, 2024-11)},
  organization = {Amazon Web Services, What's New},
  date    = {2024-11-25},
  url     = {https://aws.amazon.com/about-aws/whats-new/2024/11/amazon-s3-functionality-conditional-writes/},
  note    = {Accessed 2026-12. Digest. Exact title unverified (the digest did not report it). The announcement text describes a mismatch as blocking the write; the User Guide specifies 412 and the guide is followed.}
}
@article{Armbrust2020,
  author  = {Michael Armbrust and Tathagata Das and Liwen Sun and Burak Yavuz and Shixiong Zhu and Mukul Murthy and Joseph Torres and Herman van Hovell and Adrian Ionescu and others},
  title   = {Delta Lake: High-Performance ACID Table Storage over Cloud Object Stores},
  journal = {Proceedings of the VLDB Endowment},
  volume  = {13},
  number  = {12},
  pages   = {3411--3424},
  year    = {2020},
  url     = {https://www.vldb.org/pvldb/vol13/p3411-armbrust.pdf},
  note    = {Accessed 2026-12. Read (PDF text). Author list abbreviated.}
}
@online{Iceberg,
  title   = {Apache Iceberg documentation: Reliability},
  url     = {https://iceberg.apache.org/docs/latest/reliability/},
  note    = {Accessed 2026-12. Digest. The full specification (iceberg.apache.org/spec/) was too long to retrieve and was not read.}
}
@online{Hudi,
  title   = {Apache Hudi documentation: Concurrency Control},
  url     = {https://hudi.apache.org/docs/concurrency_control},
  note    = {Accessed 2026-12. Digest.}
}
@online{DuckLake,
  author  = {Mark Raasveldt and Hannes M{\"u}hleisen},
  title   = {The DuckLake Manifesto: SQL as a Lakehouse Format},
  url     = {https://ducklake.select/manifesto/},
  note    = {Accessed 2026-12. Digest. The page shows no publication date.}
}
```

## Algorithms and theory

```bibtex
@article{ONeil1996,
  author  = {Patrick O'Neil and Edward Cheng and Dieter Gawlick and Elizabeth O'Neil},
  title   = {The Log-Structured Merge-Tree (LSM-Tree)},
  journal = {Acta Informatica},
  year    = {1996},
  url     = {https://www.cs.umb.edu/~poneil/lsmtree.pdf},
  note    = {Accessed 2026-12. Read (author preprint marked "To be published: Acta Informatica"). Volume and pages of the journal version: unverified field, omitted.}
}
@online{LuceneTMP,
  title   = {TieredMergePolicy (Lucene 9.10.0 API documentation)},
  organization = {Apache Lucene},
  url     = {https://lucene.apache.org/core/9_10_0/core/org/apache/lucene/index/TieredMergePolicy.html},
  note    = {Accessed 2026-12. Digest.}
}
@online{GitRepack,
  title   = {git-repack documentation (--geometric, --write-midx)},
  organization = {git-scm.com},
  url     = {https://git-scm.com/docs/git-repack},
  note    = {Accessed 2026-12. Digest.}
}
@online{GitMIDX,
  title   = {multi-pack-index (Git documentation)},
  organization = {git-scm.com},
  url     = {https://git-scm.com/docs/multi-pack-index},
  note    = {Accessed 2026-12. Digest.}
}
@article{Thaler1998,
  author  = {David G. Thaler and Chinya V. Ravishankar},
  title   = {Using Name-Based Mappings to Increase Hit Rates},
  journal = {IEEE/ACM Transactions on Networking},
  volume  = {6},
  number  = {1},
  pages   = {1--14},
  month   = {February},
  year    = {1998},
  url     = {https://www.cs.ucr.edu/~ravi/Papers/Jrnl/HRW98.pdf},
  note    = {Accessed 2026-12. Read (PDF text). Manuscript received 1996-11-26. The 1996 technical report often cited for rendezvous hashing was not located and is not cited.}
}
@techreport{Demers1989,
  author  = {Alan Demers and Mark Gealy and Dan Greene and Carl Hauser and Wes Irish and John Larson and Sue Manning and Scott Shenker and Howard Sturgis and Dan Swinehart and Doug Terry and Don Woods},
  title   = {Epidemic Algorithms for Replicated Database Maintenance},
  institution = {Xerox Palo Alto Research Center},
  number  = {CSL-89-1},
  year    = {1989},
  url     = {https://ftp.mirrorservice.org/sites/www.bitsavers.org/pdf/xerox/parc/techReports/CSL-89-1_Epidemic_Algorithms_for_Replicated_Database_Maintenance.pdf},
  note    = {Accessed 2026-12. Read (PDF text). States that an earlier version appeared at the Sixth ACM Symposium on Principles of Distributed Computing (PODC), Vancouver, August 1987, pages 1 to 12. The PODC author list is shorter (a search result listed nine authors); this entry is the expanded report.}
}
@inproceedings{Das2002,
  author  = {Abhinandan Das and Indranil Gupta and Ashish Motivala},
  title   = {SWIM: Scalable Weakly-consistent Infection-style Process Group Membership Protocol},
  url     = {https://www.cs.cornell.edu/projects/Quicksilver/public_pdfs/SWIM.pdf},
  note    = {Accessed 2026-12. Read (PDF text). Venue and year (DSN 2002) are from memory and not stated in the extracted text: unverified field.}
}
@inproceedings{Skeen1981,
  author  = {Dale Skeen},
  title   = {Nonblocking Commit Protocols},
  booktitle = {Proceedings of the 1981 ACM SIGMOD International Conference on Management of Data},
  pages   = {133--142},
  year    = {1981},
  url     = {https://web.eecs.umich.edu/~manosk/assets/papers/Ske81.pdf},
  note    = {Accessed 2026-12. Read (PDF text). Venue and pages from a bibliographic search result, not from the PDF text.}
}
@misc{Lamport2001,
  author  = {Leslie Lamport},
  title   = {Paxos Made Simple},
  year    = {2001},
  month   = {November},
  url     = {https://lamport.azurewebsites.net/pubs/paxos-simple.pdf},
  note    = {Accessed 2026-12. Read (PDF text, dated 01 Nov 2001). Publication venue not checked.}
}
@inproceedings{Ongaro2014,
  author  = {Diego Ongaro and John Ousterhout},
  title   = {In Search of an Understandable Consensus Algorithm (Extended Version)},
  year    = {2014},
  url     = {https://raft.github.io/raft.pdf},
  note    = {Accessed 2026-12. Read (PDF text, "Published May 20, 2014"). The USENIX ATC 2014 venue is from memory and not stated in the extracted text: unverified field.}
}
@article{HerlihyWing1990,
  author  = {Maurice P. Herlihy and Jeannette M. Wing},
  title   = {Linearizability: A Correctness Condition for Concurrent Objects},
  journal = {ACM Transactions on Programming Languages and Systems},
  volume  = {12},
  number  = {3},
  pages   = {463--492},
  month   = {July},
  year    = {1990},
  url     = {https://cs.brown.edu/~mph/HerlihyW90/p463-herlihy.pdf},
  note    = {Accessed 2026-12. Read (PDF text).}
}
@techreport{RFC9110,
  author  = {Roy T. Fielding and Mark Nottingham and Julian Reschke},
  title   = {HTTP Semantics},
  institution = {IETF},
  type    = {RFC},
  number  = {9110},
  month   = {June},
  year    = {2022},
  url     = {https://www.rfc-editor.org/rfc/rfc9110.html},
  note    = {Accessed 2026-12. Read (plain text), sections 8.8.3, 13.1.1, 13.1.2, 15.4.5. Editors are the listed authors.}
}
```

## Seen only as search snippets (not cited as evidence)

- Gitaly write-ahead log and Raft epics (gitlab.com epics 8903, 8911, 13562) and the GitLab handbook design document on Gitaly transaction management: only search-result descriptions were seen; the handbook page was fetched but its text was truncated before the relevant content.
- Perforce commit-edge administration pages (help.perforce.com and ftp.perforce.com manuals).
- lakeFS key-value store and branch semantics (docs pages redirected and could not be fetched; a Go package listing of `pkg/kv` was opened and shows DynamoDB, PostgreSQL, local, in-memory and other subpackages).
- The December 2020 AWS announcement of S3 strong consistency (the post could not be retrieved; the date is from memory).
