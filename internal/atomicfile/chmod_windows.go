package atomicfile

// On Windows a temp file's mode bits cannot be set the Unix way; the file
// lives in the user's own profile folder, which is what protects it there.
func isWindowsChmod(error) bool { return true }
