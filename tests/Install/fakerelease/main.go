// Command fakerelease serves a folder of release assets like GitHub does, so
// install.sh, install.ps1, the Composer shim and `fic upgrade` can be tested
// without the network:
//
//	/releases/latest                 302 to /releases/tag/v<latest>
//	/releases/download/v<X>/<file>   <dir>/v<X>/<file>
//	/api/releases                    the releases API (tag_name, assets)
//	/redirect/<scheme>/<rest>        302 to <scheme>://<rest>
//	/loop/<rest>                     302 to itself
//
// It prints its base URL on stdout (or writes it to -url-file) and serves
// until killed.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	dir := flag.String("dir", ".", "folder with one v<X.Y.Z> subfolder per release")
	latest := flag.String("latest", "", "version /releases/latest redirects to")
	urlFile := flag.String("url-file", "", "write the base URL to this file")
	flag.Parse()

	mux := http.NewServeMux()
	mux.HandleFunc("/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/releases/tag/v"+strings.TrimPrefix(*latest, "v"), http.StatusFound)
	})
	mux.HandleFunc("/releases/tag/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "release page")
	})
	mux.HandleFunc("/releases/download/", func(w http.ResponseWriter, r *http.Request) {
		rel := strings.TrimPrefix(r.URL.Path, "/releases/download/")
		if strings.Contains(rel, "..") {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(*dir, filepath.FromSlash(rel)))
	})
	mux.HandleFunc("/redirect/", func(w http.ResponseWriter, r *http.Request) {
		scheme, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/redirect/"), "/")
		http.Redirect(w, r, scheme+"://"+rest, http.StatusFound)
	})
	mux.HandleFunc("/loop/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Path, http.StatusFound)
	})
	mux.HandleFunc("/api/releases", func(w http.ResponseWriter, r *http.Request) {
		entries, _ := os.ReadDir(*dir)
		list := []map[string]any{}
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), "v") {
				continue
			}
			files, _ := os.ReadDir(filepath.Join(*dir, e.Name()))
			assets := []map[string]string{}
			for _, f := range files {
				assets = append(assets, map[string]string{"name": f.Name()})
			}
			list = append(list, map[string]any{"tag_name": e.Name(), "draft": false, "prerelease": strings.Contains(e.Name(), "-"), "assets": assets})
		}
		json.NewEncoder(w).Encode(list)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	if *urlFile != "" {
		if err := os.WriteFile(*urlFile, []byte(base+"\n"), 0o644); err != nil {
			log.Fatal(err)
		}
	} else {
		fmt.Println(base)
	}
	log.Fatal(http.Serve(ln, mux))
}
