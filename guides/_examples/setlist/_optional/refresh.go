package setlist

import "frankgo.dev/frank/vite"

func refreshURL(assets *vite.Assets) string {
	entry, err := assets.Entry("@react-refresh")
	if err != nil {
		return ""
	}
	return entry.Scripts[len(entry.Scripts)-1]
}
