package compaction

import (
	"github.com/SumitKumar-17/distributed-git/internal/git"
	"github.com/SumitKumar-17/distributed-git/internal/materializer"
)

func openLocal(r *materializer.Replica, repo string) (*git.Repo, error) { return git.Open(r.Dir(repo)) }
