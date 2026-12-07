package main

import (
	"log"
	"syscall"
	"time"
)

// MinFreeBytes: below this free space the oldest finished VODs are deleted.
const MinFreeBytes int64 = 10 << 30

// StaleTimeout: a recording without any upload for this long is finalized.
const StaleTimeout = 15 * time.Minute

func diskSpace(path string) (free, total int64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0
	}
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Blocks) * int64(st.Bsize)
}

// Cleanup deletes the oldest finished VODs while free space is below MinFreeBytes.
func (srv *Server) Cleanup() {
	free, _ := diskSpace(srv.store.Root())
	for _, id := range pickDeletions(srv.store.List(), free, MinFreeBytes) {
		log.Printf("auto-delete %s (free space %.1f GB)", id, float64(free)/(1<<30))
		_ = srv.store.Delete(id)
	}
}

// Maintain finalizes stale sessions, resumes interrupted finalizations and
// runs the disk cleanup. Call once at startup, then periodically.
func (srv *Server) Maintain(startup bool) {
	if startup {
		srv.rebuildMatches()
	}
	for _, m := range srv.store.List() {
		if startup && m.Status == StatusRecording {
			// Server downtime is not client inactivity: give the client time to resume.
			_ = srv.store.Update(m.ID, func(mm *Meta) { mm.LastActivity = time.Now() })
		}
		if startup && m.Status == StatusFinalizing {
			log.Printf("resuming finalize of %s", m.ID)
			srv.finalize(m.ID)
		}
	}
	for _, id := range srv.store.Stale(time.Now(), StaleTimeout) {
		log.Printf("session %s stale, finalizing", id)
		_ = srv.store.Update(id, func(m *Meta) { m.Status = StatusFinalizing })
		srv.finalize(id)
	}
	srv.Cleanup()
}
