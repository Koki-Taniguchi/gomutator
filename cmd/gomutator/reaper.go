package main

const reaperChildEnv = "GOMUTATOR_REAPER_CHILD"

// needReaperChild reports whether the engine must re-exec itself as a child so
// orphaned grandchildren are not re-parented to the engine PID (which would
// make their ppid equal GOMUTATOR_ENGINE and mistake them for workers).
func needReaperChild(pid int, subreaper bool, alreadyChild bool) bool {
	return !alreadyChild && (pid == 1 || subreaper)
}
