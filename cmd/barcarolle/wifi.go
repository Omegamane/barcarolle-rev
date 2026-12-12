package main

// Wi-Fi transfer: the server inside the APK fetches the game's bundles from the PC over the home network,
// so a phone needs no cable and no adb (Android 11+ lets no other app write into the game's folder).
//
// The PC makes the app with transfer.json inside: a random code, the PC's network addresses and the size
// and SHA-256 of every bundle the game uses. While the menu waits, the PC shares exactly those files,
// read-only, to requests carrying the code. The phone checks each file against the size and checksum it
// was given, so nobody else on the network can slip in a changed file, and writes it straight into the
// game's Unity cache. A phone with every bundle never touches the network.

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	transferFile = "transfer.json"
	transferPort = 8095
)

type fileSum struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type transferConfig struct {
	Token   string             `json:"token"`
	URLs    []string           `json:"urls"`    // tried in order: http://<PC address>:8095
	Bundles map[string]fileSum `json:"bundles"` // "<name>/<hash128>" -> its __data
}

// ---------------------------------------------------------------------------- the PC

// lanURLs lists this PC's private IPv4 addresses as transfer URLs, home networks (192.168.x.x) first;
// 172.16-31.x.x last, as it is often a virtual adapter (Hyper-V, WSL, Docker).
func lanURLs() []string {
	var ips []net.IP
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok {
				if ip := n.IP.To4(); ip != nil && ip.IsPrivate() {
					ips = append(ips, ip)
				}
			}
		}
	}
	rank := func(ip net.IP) int {
		switch {
		case ip[0] == 192:
			return 0
		case ip[0] == 10:
			return 1
		}
		return 2
	}
	sort.SliceStable(ips, func(i, j int) bool { return rank(ips[i]) < rank(ips[j]) })
	var urls []string
	for _, ip := range ips {
		urls = append(urls, fmt.Sprintf("http://%s:%d", ip, transferPort))
	}
	return urls
}

// bundleSums returns the size and SHA-256 of each bundle the game uses (bundle_deps.json), keeping them in
// the state folder so the next app is made in seconds.
func bundleSums(l layout) (map[string]fileSum, error) {
	b, err := os.ReadFile(l.deps)
	if err != nil {
		return nil, err
	}
	var deps map[string]struct {
		Hash128 string `json:"hash128"`
	}
	if err := json.Unmarshal(b, &deps); err != nil {
		return nil, fmt.Errorf("%s: %w", l.deps, err)
	}
	type cached struct {
		fileSum
		ModTime int64 `json:"mtime"`
	}
	cachePath := filepath.Join(filepath.Dir(l.db), "transfer-sums.json")
	old := map[string]cached{}
	if b, err := os.ReadFile(cachePath); err == nil {
		json.Unmarshal(b, &old)
	}
	keys := make([]string, 0, len(deps))
	for name, d := range deps {
		keys = append(keys, name+"/"+d.Hash128)
	}
	sort.Strings(keys)
	var (
		mu     sync.Mutex
		out    = map[string]fileSum{}
		next   = map[string]cached{}
		done   atomic.Int64
		first  error
		jobs   = make(chan string)
		wg     sync.WaitGroup
		ticker = time.NewTicker(5 * time.Second)
	)
	defer ticker.Stop()
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for key := range jobs {
				p := filepath.Join(l.cache, filepath.FromSlash(key), "__data")
				st, err := os.Stat(p)
				if err != nil {
					continue // not cached here: the game never downloaded it either
				}
				c, ok := old[key]
				if !ok || c.Size != st.Size() || c.ModTime != st.ModTime().UnixNano() {
					f, err := os.Open(p)
					if err == nil {
						h := sha256.New()
						_, err = io.Copy(h, f)
						f.Close()
						c = cached{fileSum{st.Size(), hex.EncodeToString(h.Sum(nil))}, st.ModTime().UnixNano()}
					}
					if err != nil {
						mu.Lock()
						if first == nil {
							first = err
						}
						mu.Unlock()
						continue
					}
				}
				mu.Lock()
				out[key], next[key] = c.fileSum, c
				mu.Unlock()
				done.Add(1)
			}
		}()
	}
	go func() {
		for range ticker.C {
			fmt.Printf("    ... %d of %d bundles\n", done.Load(), len(keys))
		}
	}()
	for _, k := range keys {
		jobs <- k
	}
	close(jobs)
	wg.Wait()
	if first != nil {
		return nil, first
	}
	if b, err := json.Marshal(next); err == nil {
		os.MkdirAll(filepath.Dir(cachePath), 0o755)
		os.WriteFile(cachePath, b, 0o644)
	}
	return out, nil
}

func newToken() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// transferHandler shares the listed bundles to requests carrying the code: GET /<code>/ping,
// /<code>/b/<name>/<hash128> (its __data) and /<code>/done (the phone has them all).
type transferHandler struct {
	cfg          *transferConfig
	cache        string
	files, bytes atomic.Int64
	seen         atomic.Value // the phone's address, once it has called
	done         chan struct{}
	doneOnce     sync.Once
}

func (h *transferHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if r.Method != http.MethodGet || subtle.ConstantTimeCompare([]byte(token), []byte(h.cfg.Token)) != 1 {
		http.NotFound(w, r)
		return
	}
	if h.seen.Load() == nil {
		h.seen.Store(r.RemoteAddr)
	}
	switch {
	case rest == "ping":
		io.WriteString(w, "ok\n")
	case rest == "done":
		h.doneOnce.Do(func() { close(h.done) })
		io.WriteString(w, "ok\n")
	case strings.HasPrefix(rest, "b/"):
		key := strings.TrimPrefix(rest, "b/")
		sum, ok := h.cfg.Bundles[key] // only the files listed in the app: no other path can be asked for
		if !ok {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(filepath.Join(h.cache, filepath.FromSlash(key), "__data"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Length", fmt.Sprint(sum.Size))
		w.Header().Set("Content-Type", "application/octet-stream")
		n, _ := io.Copy(w, io.LimitReader(f, sum.Size))
		h.files.Add(1)
		h.bytes.Add(n)
	default:
		http.NotFound(w, r)
	}
}

// serveTransfer shares the bundles until the player presses Enter, showing the phone's progress.
func serveTransfer(cache string, cfg *transferConfig, in *bufio.Reader) error {
	ln, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", transferPort))
	if err != nil {
		return fmt.Errorf("sharing the game data on port %d: %w (is another barcarolle window doing it?)", transferPort, err)
	}
	h := &transferHandler{cfg: cfg, cache: cache, done: make(chan struct{})}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go srv.Serve(ln)
	defer srv.Close()

	var total int64
	for _, s := range cfg.Bundles {
		total += s.Size
	}
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		var lastFiles int64 = -1
		announced := false
		for {
			select {
			case <-stop:
				return
			case <-h.done:
				fmt.Printf("\n  The phone has all the game data (%d bundles sent this time). Press Enter to finish.\n", h.files.Load())
				return
			case <-t.C:
				if a := h.seen.Load(); a != nil && !announced {
					fmt.Printf("  The phone connected (%v).\n", a)
					announced = true
				}
				if f := h.files.Load(); f != lastFiles && announced {
					fmt.Printf("  sent %d bundles, %s (of at most %d, %s)\n", f, human(h.bytes.Load()), len(cfg.Bundles), human(total))
					lastFiles = f
				}
			}
		}
	}()
	fmt.Printf("\n  Sharing the game data at %s.\n  Press Enter to stop sharing.\n", strings.Join(cfg.URLs, ", "))
	in.ReadString('\n')
	close(stop)
	return nil
}

// ---------------------------------------------------------------------------- the phone

// transferClient fetches missing bundles from the PC into the game's Unity cache.
type transferClient struct {
	cfg        *transferConfig
	unity, tmp string
	client     *http.Client

	mu       sync.Mutex
	base     string                   // the URL that answered
	inflight map[string]chan struct{} // bundles being fetched
	seq      int
	urgent   atomic.Int32 // bundles the game is waiting for: the bulk transfer pauses between files meanwhile
}

// loadTransfer reads the transfer the app was made with; nil when it has none.
func loadTransfer(dir, unity string) *transferClient {
	b, err := os.ReadFile(filepath.Join(dir, transferFile))
	if err != nil || unity == "" {
		return nil
	}
	var cfg transferConfig
	if err := json.Unmarshal(b, &cfg); err != nil || cfg.Token == "" || len(cfg.URLs) == 0 {
		log.Printf("wifi transfer: %s unreadable (%v)", transferFile, err)
		return nil
	}
	tmp := filepath.Join(dir, ".wifi")
	os.RemoveAll(tmp)
	return &transferClient{cfg: &cfg, unity: unity, tmp: tmp, inflight: map[string]chan struct{}{},
		client: &http.Client{Timeout: 10 * time.Minute}}
}

func (t *transferClient) path(key string) string {
	return filepath.Join(t.unity, filepath.FromSlash(key), "__data")
}

func (t *transferClient) missing() (keys []string, size int64) {
	for k, s := range t.cfg.Bundles {
		if !exists(t.path(k)) {
			keys = append(keys, k)
			size += s.Size
		}
	}
	sort.Strings(keys)
	return keys, size
}

// discover finds the PC: the first of its addresses that answers.
func (t *transferClient) discover() string {
	t.mu.Lock()
	base := t.base
	t.mu.Unlock()
	if base != "" {
		return base
	}
	quick := &http.Client{Timeout: 3 * time.Second}
	for _, u := range t.cfg.URLs {
		resp, err := quick.Get(u + "/" + t.cfg.Token + "/ping")
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.mu.Lock()
			t.base = u
			t.mu.Unlock()
			log.Printf("wifi transfer: the PC answered at %s", u)
			return u
		}
	}
	return ""
}

// get fetches one bundle (once, however many ask), checks its size and checksum and puts it in place.
func (t *transferClient) get(key string) error {
	sum, ok := t.cfg.Bundles[key]
	if !ok || !filepath.IsLocal(filepath.FromSlash(key)) || strings.Contains(key, `\`) {
		return fmt.Errorf("%s: not a bundle of this app", key)
	}
	for {
		if exists(t.path(key)) {
			return nil
		}
		t.mu.Lock()
		wait, busy := t.inflight[key]
		if !busy {
			wait = make(chan struct{})
			t.inflight[key] = wait
			t.seq++
		}
		seq := t.seq
		t.mu.Unlock()
		if busy {
			<-wait
			continue
		}
		err := t.fetch(key, sum, seq)
		t.mu.Lock()
		delete(t.inflight, key)
		t.mu.Unlock()
		close(wait)
		return err
	}
}

func (t *transferClient) fetch(key string, sum fileSum, seq int) error {
	base := t.discover()
	if base == "" {
		return errors.New("the PC doesn't answer")
	}
	resp, err := t.client.Get(base + "/" + t.cfg.Token + "/b/" + key)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", key, resp.Status)
	}
	if err := os.MkdirAll(t.tmp, 0o770); err != nil {
		return err
	}
	tmp := filepath.Join(t.tmp, fmt.Sprintf("%d.part", seq))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o660)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, sum.Size+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && (n != sum.Size || hex.EncodeToString(h.Sum(nil)) != sum.SHA256) {
		err = fmt.Errorf("%s: the file received differs from the one the app was made with (size %d, want %d)", key, n, sum.Size)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	dir := filepath.Dir(t.path(key))
	if err := os.MkdirAll(dir, 0o770); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "__info"), []byte(fmt.Sprintf("-1\n%d\n1\n__data\n", time.Now().Unix())), 0o660); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, t.path(key))
}

// fetchBundle is the server's BundleFetch: a bundle the game asks for before the transfer brought it.
func (t *transferClient) fetchBundle(name, hash string) (string, error) {
	key := name + "/" + hash
	if _, ok := t.cfg.Bundles[key]; !ok {
		return "", errors.New("not in the transfer")
	}
	t.urgent.Add(1)
	defer t.urgent.Add(-1)
	if err := t.get(key); err != nil {
		return "", err
	}
	return t.path(key), nil
}

// run fetches every missing bundle: it waits up to 30 minutes for the PC to answer, then fetches with
// four connections, and tells the PC when the phone has them all.
func (t *transferClient) run() {
	keys, size := t.missing()
	if len(keys) == 0 {
		return
	}
	log.Printf("wifi transfer: %d bundles (%s) missing; looking for the PC at %s", len(keys), human(size), strings.Join(t.cfg.URLs, ", "))
	if free := freeBytes(t.unity); free >= 0 && size+256<<20 > free {
		log.Printf("wifi transfer: not enough space: %s needed, %s free (keep 256 MB spare); stopped", human(size), human(free))
		return
	}
	deadline := time.Now().Add(30 * time.Minute)
	for t.discover() == "" {
		if time.Now().After(deadline) {
			log.Printf("wifi transfer: the PC didn't answer in 30 minutes (same Wi-Fi? the menu sharing? the firewall?); stopped")
			return
		}
		time.Sleep(10 * time.Second)
	}
	var (
		jobs        = make(chan string)
		wg          sync.WaitGroup
		got, failed atomic.Int64
		start       = time.Now()
		lastLog     atomic.Int64
	)
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range jobs {
				for t.urgent.Load() > 0 { // the game's own requests first: on a slow network it waits otherwise
					time.Sleep(50 * time.Millisecond)
				}
				var err error
				for try := 0; try < 3; try++ {
					if err = t.get(k); err == nil {
						break
					}
					time.Sleep(time.Duration(try+1) * 2 * time.Second)
				}
				if err != nil {
					failed.Add(1)
					log.Printf("wifi transfer: %v", err)
					continue
				}
				if n := got.Add(1); time.Since(time.Unix(0, lastLog.Load())) > 10*time.Second {
					lastLog.Store(time.Now().UnixNano())
					log.Printf("wifi transfer: %d of %d bundles", n, len(keys))
				}
			}
		}()
	}
	for _, k := range keys {
		jobs <- k
	}
	close(jobs)
	wg.Wait()
	os.RemoveAll(t.tmp)
	log.Printf("wifi transfer: %d bundles fetched, %d failed, in %s", got.Load(), failed.Load(), time.Since(start).Round(time.Second))
	if rest, _ := t.missing(); len(rest) == 0 {
		if resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(t.discover() + "/" + t.cfg.Token + "/done"); err == nil {
			resp.Body.Close()
		}
	}
}
