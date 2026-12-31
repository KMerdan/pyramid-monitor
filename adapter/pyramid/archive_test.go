package pyramid

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Sparse files exercise the byte budget without storing or reading large payloads.
func fillBudget(t *testing.T, dir string) {
	t.Helper()
	for i := 0; i < maxBytes/maxFile; i++ {
		path := filepath.Join(dir, fmt.Sprintf("part-%d", i))
		write(t, path, "")
		must(t, os.Truncate(path, maxFile))
	}
}

func TestArchiveByteBudget(t *testing.T) {
	for _, snapshot := range []bool{false, true} {
		t.Run(fmt.Sprintf("snapshot=%t", snapshot), func(t *testing.T) {
			cfg := disposable(t)
			log := synthetic54(t, cfg)
			if snapshot {
				log.extra += " --snapshot"
				log.respond = func(string) string { return reply }
			}
			before, err := log.reader().Read(t.Context(), fixedClock)
			must(t, err)
			archive := filepath.Join(cfg.Root, ".pyramid", "archives", "previous", ".pyramid")
			fillBudget(t, archive)
			marker := filepath.Join(archive, "state.json")
			write(t, marker, "PRIVATE")
			fillBudget(t, filepath.Join(archive, "history", "records"))
			r := log.reader()
			after, err := r.Read(t.Context(), fixedClock)
			must(t, err)
			if after.Atomic != snapshot || !reflect.DeepEqual(before, after) {
				t.Fatal("archived bytes changed the current observation")
			}
			// An edit deep inside the archive still invalidates a read in flight.
			respond := log.respond
			log.respond = func(query string) string {
				write(t, marker, "PRIVATE changed")
				return respond(query)
			}
			rejected(t, r, ErrChanged)
		})
	}
}

func TestArchiveBudgetBoundaries(t *testing.T) {
	for _, name := range []string{"live", "history", "nested", "prefix", "scripts", "checkpoints", "large-file", "link"} {
		t.Run(name, func(t *testing.T) {
			cfg := disposable(t)
			log := synthetic(t, cfg)
			meta := filepath.Join(cfg.Root, ".pyramid")
			archived := filepath.Join(meta, "archives", "old", "file")
			want := ErrLimit
			switch name {
			case "live":
				fillBudget(t, filepath.Dir(archived))
				fillBudget(t, filepath.Join(meta, "reports"))
			case "history":
				fillBudget(t, filepath.Join(meta, "history", "records"))
			case "nested":
				fillBudget(t, filepath.Join(meta, "reports", "archives"))
			case "prefix":
				fillBudget(t, filepath.Join(meta, "archives-old"))
			case "scripts":
				fillBudget(t, filepath.Join(cfg.Runtime, "scripts", "archives"))
			case "checkpoints":
				path := checkpointFile(cfg)
				write(t, path, "one more byte")
				fillBudget(t, filepath.Join(filepath.Dir(path), "archives"))
			case "large-file":
				write(t, archived, "")
				must(t, os.Truncate(archived, maxFile+1))
			case "link":
				must(t, os.MkdirAll(filepath.Dir(archived), 0700))
				must(t, os.Symlink(filepath.Join(cfg.Root, "tracked"), archived))
				want = ErrScope
			}
			if _, err := bind(t.Context(), cfg, log.run); err != want || len(log.calls)+len(log.probes) != 0 {
				t.Fatalf("expected %v before runtime launch, got %v", want, err)
			}
		})
	}
}

func TestArchiveNameOnlyExemptsDirectoryContents(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "archives")
	fillBudget(t, root)
	must(t, os.Mkdir(path, 0700))
	_, err := inventoryTree(t.Context(), root, path)
	must(t, err) // exactly 64 MiB and an empty archive directory
	must(t, os.Remove(path))
	write(t, path, "x")
	if _, err := inventoryTree(t.Context(), root, path); err != ErrLimit {
		t.Fatalf("ordinary file named archives was not counted: %v", err)
	}
}
