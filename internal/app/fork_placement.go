package app

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Bind the two setting reads to the variables actually tested by the fork guard.
const jsName = "[a-zA-Z_$][a-zA-Z0-9_$]*"
const jsQuote = "['\"`]"
const settingRead = "(" + jsName + ")\\s*=\\s*(" + jsName + ")\\s*\\.\\s*readSetting\\s*\\(\\s*" + jsQuote
const readEnd = jsQuote + "\\s*\\)"
const unset = "\\s*===\\s*(?:void\\s+0|undefined)"

var forkGuard = regexp.MustCompile(settingRead + "(sidebarCustomSectionsEnabled|useAppServerCustomSections)" + readEnd +
	"\\s*(?:,|;\\s*(?:const|let|var)\\s+)\\s*" + settingRead + "(sidebarCustomSectionsEnabled|useAppServerCustomSections)" + readEnd +
	"\\s*;?\\s*if\\s*\\(\\s*((" + jsName + ")" + unset + "\\s*\\|\\|\\s*(" + jsName + ")" + unset + ")\\s*\\)\\s*\\{?\\s*return\\s*\\{\\s*status\\s*:\\s*" + jsQuote + "not-ready" + jsQuote + "\\s*,\\s*reason\\s*:\\s*" + jsQuote + "execution-config-loading" + jsQuote)

func repairForkGuard(data []byte) []byte {
	if !bytes.Contains(data, []byte("sidebarCustomSectionsEnabled")) {
		return data
	}
	var out bytes.Buffer
	last := 0
	for _, m := range forkGuard.FindAllSubmatchIndex(data, -1) {
		group := func(n int) string { return string(data[m[2*n]:m[2*n+1]]) }
		first, second := group(1), group(4)
		left, right := group(8), group(9)
		if group(2) != group(5) || group(3) == group(6) || first == second || !(first == left && second == right || first == right && second == left) {
			continue
		}
		out.Write(data[last:m[14]])
		out.WriteString(group(2) + ".accountId()!=null&&(")
		out.Write(data[m[14]:m[15]])
		out.WriteByte(')')
		last = m[15]
	}
	if last == 0 {
		return data
	}
	out.Write(data[last:])
	return out.Bytes()
}

func (a *App) patchForkPlacement(ex Extension) error {
	if a.forkScan == nil {
		a.forkScan = make(map[string]os.FileInfo)
	}
	for _, dir := range []string{"out", "webview"} {
		root := filepath.Join(ex.Directory, dir)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			switch strings.ToLower(filepath.Ext(path)) {
			case ".js", ".mjs", ".cjs":
			default:
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			old := a.forkScan[path]
			if old != nil && os.SameFile(info, old) && info.Size() == old.Size() && info.ModTime() == old.ModTime() {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fixed := repairForkGuard(data)
			if len(fixed) != len(data) {
				if err := a.ReplaceBytes(path, fixed, info.Mode().Perm()); err != nil {
					return err
				}
			}
			a.forkScan[path] = info
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}
