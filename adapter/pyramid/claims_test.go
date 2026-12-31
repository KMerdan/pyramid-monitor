package pyramid

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResourceClaimsDuringRead(t *testing.T) {
	cfg := disposable(t)
	log := synthetic54(t, cfg)
	log.extra += " --snapshot"
	meta := filepath.Join(cfg.Root, ".pyramid")
	tmp := filepath.Join(meta, "local-v1/.local-write-claims")
	r := log.reader()
	for _, name := range []string{"local-v1/resources.json", "local-v1/resources.commit.json", "resource-claims.json"} {
		path := filepath.Join(meta, name)
		write(t, path, "{}")
		log.respond = func(string) string {
			write(t, tmp, `{"revision":2}`)
			return reply
		}
		_, err := r.Read(t.Context(), fixedClock)
		must(t, err)
		log.respond = func(string) string {
			must(t, os.Rename(tmp, path))
			return reply
		}
		_, err = r.Read(t.Context(), fixedClock)
		must(t, err)
	}
	log.respond = func(string) string {
		write(t, filepath.Join(meta, "state.json"), "{}")
		return reply
	}
	rejected(t, r, ErrChanged)
	write(t, filepath.Join(meta, "local-v1/switch.json"), "{}")
	rejected(t, r, errStorage)
}
