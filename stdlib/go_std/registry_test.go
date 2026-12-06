package go_std

import (
	"fmt"
	"sync"
	"testing"

	"bramandscript/object"
)

func TestRegistryConcurrentAccess(t *testing.T) {
	var wg sync.WaitGroup
	const workers = 32
	const iters = 100

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				name := fmt.Sprintf("audit_mod_%d_%d", id%4, i%5)
				RegisterModule(name, "concurrent test", map[string]*object.Builtin{})
				_, _ = GetModule(name)
				_ = AllModules()
			}
		}(w)
	}
	wg.Wait()
}
