package node

import (
	"context"
	"path/filepath"
	"sync"

	"github.com/SumitKumar-17/distributed-git/internal/git"
	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/materializer"
)

// repoExists reports whether repo has ever been published (its index object
// exists). Repositories this node already holds skip the store round trip.
// Reads of a repository that does not exist must not create local state: a
// bare GET of a random name would otherwise materialize an empty repository
// that anti-entropy then scrubs forever.
func (n *Node) repoExists(ctx context.Context, repo string) (bool, error) {
	if _, ok := n.known.Load(repo); ok {
		return true, nil
	}
	_, ver, err := index.Load(ctx, n.Cfg.Store, repo)
	if err != nil {
		return false, err
	}
	return ver != "", nil
}

var emptyMu sync.Mutex

// emptyRepo returns the shared empty bare repository served for repositories
// that do not exist yet (read only: pushes always go through Push). Like git
// http-backend on an empty directory, a clone of it yields the "empty
// repository" warning, and the first push then creates the real repository.
func (n *Node) emptyRepo(ctx context.Context) (*git.Repo, error) {
	emptyMu.Lock()
	defer emptyMu.Unlock()
	dir := filepath.Join(n.Cfg.DataDir, materializer.EmptyName)
	if lr, err := git.Open(dir); err == nil && lr.Intact() {
		return lr, nil
	}
	return git.Init(ctx, dir)
}

// readRepo returns the repository a read request is served from, with a lease
// held for the whole request (release must be called). For a repository that
// does not exist it is the shared empty repository and nothing is created.
func (n *Node) readRepo(ctx context.Context, repo string) (*git.Repo, func(), error) {
	ok, err := n.repoExists(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		lr, err := n.emptyRepo(ctx)
		return lr, func() {}, err
	}
	return n.Acquire(ctx, repo)
}
