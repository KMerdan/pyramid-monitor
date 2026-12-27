package store

import (
	"fmt"
	"syscall"
)

func birth(_ string, st *syscall.Stat_t) string {
	return fmt.Sprintf("%d.%d", st.Birthtimespec.Sec, st.Birthtimespec.Nsec)
}
