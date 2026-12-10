package runtime

import "os"

func artifactChangeTime(info os.FileInfo) int64 {
	return info.ModTime().UnixNano()
}
