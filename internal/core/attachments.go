package core

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const maxAttachment = 10 << 20

var imageExt = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".svg": true}
var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// SaveAttachment stores a base64 image under <home>/workspaces/<key>/attachments
// (or <home>/attachments when key is empty) and returns its absolute path.
func SaveAttachment(home, key, name, dataB64 string) (string, error) {
	base := unsafeName.ReplaceAllString(filepath.Base(name), "_")
	ext := strings.ToLower(filepath.Ext(base))
	if !imageExt[ext] {
		return "", fmt.Errorf("unsupported image type %q (png, jpg, gif, webp, svg)", ext)
	}
	if len(dataB64) > maxAttachment*4/3+4 {
		return "", errors.New("image too large (max 10 MB)")
	}
	data, err := base64.StdEncoding.DecodeString(dataB64)
	if err != nil {
		return "", fmt.Errorf("decode image: %w", err)
	}
	if len(data) > maxAttachment {
		return "", errors.New("image too large (max 10 MB)")
	}
	dir := filepath.Join(home, "attachments")
	if key != "" {
		dir = filepath.Join(WorkspacesDir(home), unsafeName.ReplaceAllString(filepath.Base(key), "_"), "attachments")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, fmt.Sprintf("%d-%s", time.Now().UnixMilli(), base))
	return p, os.WriteFile(p, data, 0o644)
}

// AttachmentHandler serves GET /attachments/<abs path> for image files under
// the conveyor home, so the webview can show them. SVG (pasted or agent-drawn, scripts blocked) and any .html under the home (the interactive approach.html: inline scripts only, no network) are served too, never uploaded.
func AttachmentHandler(home string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest, ok := strings.CutPrefix(r.URL.Path, "/attachments/")
		if !ok || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		p := filepath.Clean("/" + rest)
		ext := strings.ToLower(filepath.Ext(p))
		if !strings.HasPrefix(p, home+string(filepath.Separator)) || !imageExt[ext] && ext != ".svg" && ext != ".html" {
			http.NotFound(w, r)
			return
		}
		switch ext {
		case ".svg":
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; script-src 'none'")
		case ".html":
			// Inline script and style only; no network, forms or same-origin access (also if opened directly).
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src data:; font-src data:; connect-src 'none'; form-action 'none'; base-uri 'none'; sandbox allow-scripts")
		}
		http.ServeFile(w, r, p)
	})
}

var clipboardPNG = regexp.MustCompile(`data PNGf([0-9A-Fa-f]+)`)

var errNoClipboardImage = errors.New("no image on the clipboard")

// runCmd is swapped in tests.
var runCmd = func(name string, args ...string) ([]byte, error) { return exec.Command(name, args...).Output() }

// clipboardImageB64 returns the clipboard image as base64 PNG. Webviews (WKWebView, WebKitGTK) give
// an image-only paste event no data, so the app reads the clipboard natively with one tool per OS.
func clipboardImageB64() (string, error) {
	switch runtime.GOOS {
	case "darwin":
		out, err := runCmd("osascript", "-e", "the clipboard as «class PNGf»")
		if err != nil {
			return "", errNoClipboardImage
		}
		m := clipboardPNG.FindSubmatch(out)
		if m == nil {
			return "", errNoClipboardImage
		}
		data, err := hex.DecodeString(string(m[1]))
		if err != nil {
			return "", fmt.Errorf("decode clipboard image: %w", err)
		}
		return base64.StdEncoding.EncodeToString(data), nil
	case "linux":
		// ponytail: Wayland then X11; users need wl-clipboard or xclip installed.
		for _, c := range [][]string{{"wl-paste", "--type", "image/png"}, {"xclip", "-selection", "clipboard", "-t", "image/png", "-o"}} {
			if out, err := runCmd(c[0], c[1:]...); err == nil && len(out) > 0 {
				return base64.StdEncoding.EncodeToString(out), nil
			}
		}
	case "windows":
		out, err := runCmd("powershell", "-NoProfile", "-STA", "-Command",
			"Add-Type -AssemblyName System.Windows.Forms; $i=[Windows.Forms.Clipboard]::GetImage(); if(-not $i){exit 1}; "+
				"$m=New-Object IO.MemoryStream; $i.Save($m,[Drawing.Imaging.ImageFormat]::Png); [Convert]::ToBase64String($m.ToArray())")
		if b := strings.TrimSpace(string(out)); err == nil && b != "" {
			return b, nil
		}
	}
	return "", errNoClipboardImage
}

// SaveClipboardImage stores the PNG on the system clipboard (macOS, Linux, Windows).
func SaveClipboardImage(home, key string) (string, error) {
	b, err := clipboardImageB64()
	if err != nil {
		return "", err
	}
	return SaveAttachment(home, key, "image.png", b)
}
