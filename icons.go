package main

import (
	"path/filepath"
	"strings"
)

var iconByExtension = func() map[string]string {
	m := map[string]string{}
	for icon, extensions := range map[string]string{
		"image":   "jpg jpeg png gif webp avif heic heif bmp tif tiff svg ico raw cr2 cr3 nef arw dng psd ai xcf",
		"video":   "mp4 m4v mov mkv webm avi wmv mpg mpeg flv 3gp mts m2ts",
		"audio":   "mp3 m4a wav flac ogg oga opus aac wma aiff mid midi",
		"archive": "zip 7z rar tar gz tgz bz2 xz zst",
		"pdf":     "pdf",
		"text":    "txt md rtf doc docx odt pages epub log",
		"sheet":   "xls xlsx xlsm ods csv tsv numbers",
		"slides":  "ppt pptx pps ppsx odp key",
		"code":    "html htm css js ts json xml yaml yml toml ini sh ps1 bat py go java c h cpp cs php rb rs sql",
		"app":     "exe msi apk dmg pkg deb rpm appimage iso img jar",
	} {
		for _, ext := range strings.Fields(extensions) {
			m["."+ext] = icon
		}
	}
	return m
}()

// Icon names the symbol for the type of the file, see file-icon in layout.html.
func (f fileView) Icon() string {
	return iconByExtension[strings.ToLower(filepath.Ext(f.Name))]
}
