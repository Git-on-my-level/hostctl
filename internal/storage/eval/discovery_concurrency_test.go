package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestSharedReadersBoundedAndInterruptedTransactionsResume(t *testing.T) {
	for _, readers := range []int{1, 2, 4, 16} {
		for _, deadline := range []bool{false, true} {
			t.Run(fmt.Sprintf("readers-%d/deadline-%t", readers, deadline), func(t *testing.T) {
				root := t.TempDir()
				for _, dir := range []string{"a/build", "b/build", "c/build", "d/build", "e/build", "f/build"} {
					if err := os.MkdirAll(filepath.Join(root, "tree", dir), 0700); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(root, "tree", ".git"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				class := stagedArtifactClass(root, 1, 4)
				class.HandlerParameters.Discovery.PruneAtArtifactMatch = false
				group := stagedGroups(map[string]config.Class{"a": class, "b": class})[0]
				baseline, err := (&Schedule{SharedDiscoveryReaders: 1}).discoverShared(context.Background(), group)
				if err != nil {
					t.Fatal(err)
				}
				s := &Schedule{SharedDiscoveryReaders: readers}
				ctx, cancel := context.WithCancel(context.Background())
				if deadline {
					cancel()
					ctx, cancel = context.WithTimeout(context.Background(), time.Second)
				}
				defer cancel()
				entered := make(chan struct{}, 6)
				release := make(chan struct{})
				var active, peak atomic.Int32
				done := make(chan error, 1)
				go func() {
					_, err := s.discoverSharedWithReader(ctx, group, func(path string) ([]fs.DirEntry, error) {
						if filepath.Dir(path) == filepath.Join(root, "tree") && filepath.Base(path) != ".git" {
							n := active.Add(1)
							for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
							}
							entered <- struct{}{}
							<-release
							defer active.Add(-1)
						}
						return readDiscoveryDirectory(path)
					})
					done <- err
				}()
				// The whole available batch must actually overlap, with no extra reader.
				for i := 0; i < min(readers, 6); i++ {
					select {
					case <-entered:
					case <-time.After(5 * time.Second):
						close(release)
						t.Fatal("readers did not overlap")
					}
				}
				if deadline {
					<-ctx.Done()
				} else {
					cancel()
				}
				select {
				case <-done:
					close(release)
					t.Fatal("walk returned while readers still in flight")
				default:
				}
				close(release)
				err = <-done
				wantErr := context.Canceled
				if deadline {
					wantErr = context.DeadlineExceeded
				}
				if !errors.Is(err, wantErr) || active.Load() != 0 || peak.Load() != int32(min(readers, 6)) {
					t.Fatalf("interruption/bound/join: err=%v active=%d peak=%d", err, active.Load(), peak.Load())
				}
				// None of the canceled batch's names or children may have committed.
				q := s.Discovery[group.key].Shared
				if len(q.Pending) != 6 {
					t.Fatalf("in-flight directories lost: %+v", q.Pending)
				}
				for _, result := range q.Results {
					if len(result.Found) != 0 {
						t.Fatal("partial names committed")
					}
				}
				encoded, err := json.Marshal(s.Discovery)
				if err != nil {
					t.Fatal(err)
				}
				resumed := &Schedule{SharedDiscoveryReaders: 4}
				if err := json.Unmarshal(encoded, &resumed.Discovery); err != nil {
					t.Fatal(err)
				}
				got, err := resumed.discoverShared(context.Background(), group)
				if err != nil || !reflect.DeepEqual(got, baseline) {
					t.Fatalf("resume lost/duplicated names: err=%v got=%+v want=%+v", err, got, baseline)
				}
			})
		}
	}
}

func TestScheduledGroupsOverlapIndependentClassesWithoutWaitingSlots(t *testing.T) {
	for _, workers := range []int{1, 2, 4} {
		t.Run(fmt.Sprint(workers), func(t *testing.T) {
			root, classes := sharedFixture(t)
			classes["z-independent"] = config.Class{}
			// Two groups, and one class depending on both, exercise dependency counting
			// and concurrent Discovery map creation/deletion alongside a solo queue.
			extra := t.TempDir()
			for _, name := range []string{"class-0", "class-1"} {
				c := classes[name]
				r := c.Roots[0]
				r.Path = extra
				c.Roots = append(append([]config.Root{}, c.Roots...), r)
				classes[name] = c
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s := &Schedule{Window: -1}
			ctx = WithSchedule(ctx, s)
			blocked, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			ctx = WithProgress(ctx, func(phase, path string) {
				if phase == "discovery_worktree" && filepath.Dir(path) == root {
					once.Do(func() { close(blocked); <-release })
				}
			})
			independent := make(chan struct{})
			finished := make(chan struct{})
			counts := map[string]int{}
			var mu sync.Mutex
			go func() {
				RunScheduledClasses(ctx, classes, []string{"class-0", "class-1", "class-2", "class-3", "z-independent"}, workers, 4, func(name string) {
					mu.Lock()
					counts[name]++
					mu.Unlock()
					if name == "z-independent" {
						// Exercise the same map locks as a real non-member discovery job.
						c := stagedArtifactClass(t.TempDir(), 1, 1)
						if _, err := s.discover(ctx, c.Roots[0], c, &Report{Name: name}); err != nil {
							t.Error(err)
						}
						close(independent)
						return
					}
					for _, root := range classes[name].Roots {
						result, ok := sharedDiscoveryFrom(ctx, name, root)
						if !ok || result.err != nil || result.names == nil {
							t.Errorf("member started before group completion: %s %+v", name, result)
						}
					}
				})
				close(finished)
			}()
			select {
			case <-independent:
			case <-ctx.Done():
				close(release)
				<-finished
				t.Fatal("members occupied slots before independent class")
			}
			select {
			case <-blocked:
			case <-ctx.Done():
				close(release)
				<-finished
				t.Fatal("group never started")
			}
			mu.Lock()
			early := len(counts) != 1
			mu.Unlock()
			close(release)
			<-finished
			if early {
				t.Fatal("member ran while its group was blocked")
			}
			for name := range classes {
				if counts[name] != 1 {
					t.Fatalf("%s evaluated %d times", name, counts[name])
				}
			}
			if len(s.Discovery) != 0 {
				t.Fatal("successful scheduling left checkpoint")
			}
		})
	}
}

func TestScheduledGroupsCancelStillReportEveryMember(t *testing.T) {
	_, classes := sharedFixture(t)
	s := &Schedule{}
	ctx, cancel := context.WithCancel(WithSchedule(context.Background(), s))
	cancel()
	var mu sync.Mutex
	reports := map[string]Report{}
	RunScheduledClasses(ctx, classes, []string{"class-0", "class-1", "class-2", "class-3"}, 2, 4, func(name string) {
		report := EvaluateContext(ctx, name, classes[name], time.Now())
		mu.Lock()
		reports[name] = report
		mu.Unlock()
	})
	if len(reports) != len(classes) || !s.Deferred || len(s.Discovery) != 1 {
		t.Fatal("cancellation lost reports or checkpoint")
	}
	for name, report := range reports {
		if report.State != "indeterminate" || len(report.Candidates) != 0 || len(report.Roots) != 1 || report.Roots[0].DiscoveryComplete || report.Roots[0].DiscoveryReaders != 4 {
			t.Fatalf("%s failed open: %+v", name, report)
		}
	}
}
