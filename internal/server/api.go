package server

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"barcarolle-rev/internal/apicodec"
	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

// App.AppApiErrorCode values used here.
const (
	ErrNone                      = 0
	ErrDbConnectFailed           = 13000
	ErrMasterDataDownloadInvalid = 18000
	ErrOwnerAuthenticationFailed = 19000
	ErrOwnerNotExists            = 19001
)

// call is one decoded API request.
type call struct {
	ep    string
	req   msgpack.Map
	user  *store.User // owner whose cipherToken decoded the request (nil: built-in token)
	token []byte      // token for the reply: the one that decoded the request
	r     *http.Request
	note  string
}

func (c *call) int(key string) (int, bool) {
	v, ok := c.req.Get(key)
	if !ok {
		return 0, false
	}
	n, ok := msgpack.Int(v)
	return int(n), ok
}

func (c *call) str(key string) string {
	v, _ := c.req.Get(key)
	s, _ := v.(string)
	return s
}

// handler returns the reply map (sealed with c.token) and the X-Error-Code.
type handler func(s *Server, c *call) (any, int)

var handlers = map[string]handler{
	"Ping":                   handlePing,
	"GameStartup":            handleGameStartup,
	"MasterDataVersionCheck": handleMasterDataVersionCheck,
	"MasterDataDownload":     handleMasterDataDownload,
	"OwnerStartup":           handleOwnerStartup,
	"TutorialProgressUpdate": handleTutorialProgressUpdate,
}

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request, body []byte, rec *logRecord) {
	c := &call{ep: strings.TrimPrefix(r.URL.Path, "/api/"), r: r, token: apicodec.DefaultToken}
	d, h, hasForm := formFields(r, body)
	sig := r.Header.Get("X-User-Signature-Id")

	if hasForm {
		type cand struct {
			name  string
			token []byte
			user  *store.User
		}
		var cands []cand
		if sig != "" {
			if u := s.store.BySignature(sig); u != nil {
				cands = append(cands, cand{fmt.Sprintf("owner:%d", u.OwnerUniqueID), u.Token(), u})
			}
		}
		cands = append(cands, cand{"default", apicodec.DefaultToken, nil})
		var lastErr error
		for _, cd := range cands {
			v, err := apicodec.OpenValue(d, h, cd.token)
			if err != nil {
				lastErr = err
				continue
			}
			m, _ := v.(msgpack.Map)
			c.req, c.token, c.user = m, cd.token, cd.user
			rec.Decoded = &decodedLog{Token: cd.name, OK: true, Data: jsonData(v)}
			break
		}
		if rec.Decoded == nil {
			rec.Decoded = &decodedLog{Token: "none", Error: fmt.Sprint(lastErr)}
			rec.Body = truncate(string(body), 4000)
			code := ErrDbConnectFailed
			if sig != "" {
				// Signed request we can't open: unknown guest (server data reset?) or bad token.
				code = ErrOwnerNotExists
				if s.store.BySignature(sig) != nil {
					code = ErrOwnerAuthenticationFailed
				} else if c.ep == "OwnerStartup" && s.store.Retired(sig) {
					// Moved to another device, or deleted. Only 19000 gets the client past this: it says so and
					// starts a new guest; with 19001 it can only retry and never reaches the title screen
					// (GuestAccountAuthenticationTask.onOwnerStartupApiFailed 0x1F06D04). It also forgets its
					// login, so other unknown ones (data lost, another server) keep 19001.
					code = ErrOwnerAuthenticationFailed
				}
			}
			rec.Note = "undecodable request"
			s.writeAPI(w, rec, c, nil, code)
			return
		}
	} else if len(body) > 0 {
		rec.Body = truncate(string(body), 4000)
	}
	// Calls sealed with the built-in token still carry loginSessionToken once logged in.
	if c.user == nil && c.ep != "OwnerStartup" {
		if tok := c.str("loginSessionToken"); tok != "" {
			c.user = s.store.BySession(tok)
		}
	}

	if c.user != nil {
		s.lastUser.Store(c.user)
		s.lastByIP.Store(clientIP(r), c.user)
	}

	var resp any
	code := ErrNone
	ep, known := s.endpoints[c.ep]
	if known && ep.Auth && c.user == nil && c.ep != "OwnerStartup" {
		rec.Handler = "auth"
		rec.Note = "authenticated endpoint without a known owner"
		s.writeAPI(w, rec, c, nil, ErrOwnerAuthenticationFailed)
		return
	}
	if hf, ok := handlers[c.ep]; ok {
		rec.Handler = "handler"
		resp, code = hf(s, c)
	} else if known {
		if s.cfg.Strict {
			rec.Handler = "strict"
			code = s.cfg.UnknownErrorCode
		} else {
			// Generic: right shape, empty or stored data. Logged so real handlers get written.
			rec.Handler = "generic"
			m, note := s.shapeResponse(c.ep, c.user)
			resp, c.note = m, note
		}
	} else {
		rec.Handler = "unknown"
		code = s.cfg.UnknownErrorCode
	}
	if c.note != "" {
		rec.Note = c.note
	}
	s.writeAPI(w, rec, c, resp, code)
}

func (s *Server) writeAPI(w http.ResponseWriter, rec *logRecord, c *call, resp any, code int) {
	hdr := w.Header()
	hdr.Set("Content-Type", "text/plain")
	hdr.Set("X-Error-Code", strconv.Itoa(code))
	hdr.Set("X-Server-Time", strconv.FormatInt(s.cfg.Now().Unix(), 10))
	var out []byte
	if code == ErrNone {
		if resp == nil {
			resp = msgpack.Map{}
		}
		d, h, err := apicodec.SealValue(resp, c.token)
		if err != nil {
			hdr.Set("X-Error-Code", strconv.Itoa(ErrDbConnectFailed))
			rec.Note = "encode error: " + err.Error()
		} else {
			out = []byte("d=" + d + "&h=" + h)
		}
	}
	w.WriteHeader(http.StatusOK)
	w.Write(out)
	rec.Response = responseLog{Status: http.StatusOK, Headers: map[string]string{
		"Content-Type": hdr.Get("Content-Type"), "X-Error-Code": hdr.Get("X-Error-Code"),
		"X-Server-Time": hdr.Get("X-Server-Time")}, Size: len(out)}
	if resp != nil && c.ep != "MasterDataDownload" && c.ep != "MasterDataVersionCheck" {
		rec.Response.Data = jsonData(resp)
	}
}

func handlePing(s *Server, c *call) (any, int) { return msgpack.Map{}, ErrNone }

// GameStartup: extractGameStartupApiResponseContents (0xB0D430) reads top-level ipAddress and token.
func handleGameStartup(s *Server, c *call) (any, int) {
	return msgpack.Map{{Key: "ipAddress", Value: clientIP(c.r)}, {Key: "token", Value: c.str("token")}}, ErrNone
}

func handleMasterDataVersionCheck(s *Server, c *call) (any, int) {
	return s.master.VersionCheckResponse(), ErrNone
}

// MasterDataDownload: POST (GameRedirect, Public) or GET ?c=type.version&d=&h= (cached tables).
// Reply {records: [...]} (extractMasterDataDownloadApiResponseContents 0xB29AF4).
func handleMasterDataDownload(s *Server, c *call) (any, int) {
	t, ok := c.int("masterDataType")
	if !ok {
		return nil, ErrMasterDataDownloadInvalid
	}
	recs := s.master.Records(t)
	if recs == nil {
		c.note = fmt.Sprintf("type %d not offered", t)
		return nil, ErrMasterDataDownloadInvalid
	}
	name := s.master.Types[t]
	if tb, ok := s.master.TableByType(t); ok {
		c.note = fmt.Sprintf("%d %s v%d, %d rows", t, name, tb.VersionCode, tb.Rows)
	} else {
		c.note = fmt.Sprintf("%d %s (generated)", t, name)
	}
	return msgpack.Map{{Key: "records", Value: recs}}, ErrNone
}

// OwnerStartup (guest). A request sealed with an existing owner's cipherToken logs that owner in;
// one sealed with the built-in token (fresh install) creates a new guest. The reply is sealed with
// the request's token and carries OwnerAuthenticationUserData under "data"; cipherToken is a hex
// string (extractOwnerStartupApiResponseContents converts it with convertToBinaryFromHexadecimalString).
func handleOwnerStartup(s *Server, c *call) (any, int) {
	now := s.cfg.Now().Unix()
	u := c.user
	if u == nil {
		var err error
		u, err = s.store.Create(now, func(u *store.User) {
			s.seedStarter(u, now)
			s.dailyInformationVisuals(u, s.cfg.Now()) // this login shows them; the next one today must not
		})
		if err != nil {
			c.note = "create user: " + err.Error()
			return nil, ErrDbConnectFailed
		}
		c.note = fmt.Sprintf("new guest %d", u.OwnerUniqueID)
	} else {
		if err := s.store.Update(func() error {
			u.LoginSessionToken = s.randToken()
			if r := u.First("OwnerUserData"); r != nil {
				r["lastPlayTime"] = now
			}
			s.dailyInformationVisuals(u, s.cfg.Now())
			return nil
		}); err != nil {
			return nil, ErrDbConnectFailed
		}
		c.note = fmt.Sprintf("guest %d login", u.OwnerUniqueID)
	}
	return ownerAuth(u), ErrNone
}

func handleTutorialProgressUpdate(s *Server, c *call) (any, int) {
	if c.user == nil {
		return nil, ErrOwnerAuthenticationFailed
	}
	step, _ := c.int("tutorialStep")
	if step == tutorialAdv4 {
		// The tutorial's last part (step 700, the mission guide on the home screen) needs guide adventures
		// 7-8 and ui/tutorial/tutorial_mask_00/03/04, never cached: it would wait forever. The client
		// reloads its completed step from the refetched OwnerRecordUserData before it reaches home, and
		// MyPageScene starts the guide only while that is below 10000, so record the tutorial as done.
		step = tutorialCompleted
	}
	err := s.store.Update(func() error {
		r := c.user.First("OwnerRecordUserData")
		if r == nil {
			r = store.Record{"ownerUniqueId": c.user.OwnerUniqueID}
			c.user.Add("OwnerRecordUserData", r)
		}
		r["tutorialStep"] = step
		if step >= tutorialCompleted && toFloat(r["tutorialCompletedTime"]) == 0 {
			r["tutorialCompletedTime"] = float64(s.cfg.Now().Unix()) // UnixTime: a float64 like every other
		}
		return nil
	})
	if err != nil {
		return nil, ErrDbConnectFailed
	}
	c.note = fmt.Sprintf("tutorialStep=%d", step)
	return msgpack.Map{}, ErrNone
}
