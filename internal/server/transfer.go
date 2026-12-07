package server

// Account transfer, owner reset and birthday (Phase 7). Client flows (v1.23.0):
//
// Transfer, old device: the admin page (Transfer code). In the game, PassingCodePopupTask (bundle ui/passing_code)
// would ask for a password, but v1.23.0's header menu no longer lists it, so nothing opens it. The popup:
// twice, then TransferCodeIssue {password} (sealed with the owner's token) and a refetch of
// TransferInfoFetch; TransferCodeIssueTask.judgeCodeIssued only checks that transferCode changed, and
// the popup shows it. Every issue replaces the previous code.
//
// Transfer, new device: the title screen's transfer button (UITitleConfirmTransferCodeTask, bundle ui/title/transfer):
//  1. TransferOwnerFetch {transferCode, password} (built-in token) -> {originOwnerUniqueId,
//     originPlatformType, originDmmOwnerId, dmmAccountLinkCount}. X-Error-Code 19100 is "input wrong"
//     (judgeFetchResult 0x1E00B4C). A DMM origin on a DMM client is refused by the client itself, so the
//     origin platform is reported as GoogleAndroid (4).
//  2. OtherOwnerInfoFetch {ownerUniqueIds: [origin]} (cooking.go) fills the confirmation popup.
//  3. TransferCodeVerify {transferCode, password, oldOwnerUniqueId?} -> {data: OwnerAuthenticationUserData},
//     the same shape as OwnerStartup. The account gets new credentials here, so the old device can no
//     longer sign in (a transfer moves the account). A retry while the code is still being verified
//     returns the same credentials.
//  4. TransferCodeConsume {transferCode} (sealed with the new token) completes it.
//
// Owner reset: the title screen's delete-data button (UITitleConfirmDeleteAccountTask -> OwnerResetTask). The client
// makes a random token (OwnerResetTokenUtility, a GUID, base64) and sends it as encodedToken, which the
// server keeps opaque: OwnerResetPrepare (owner's token; 49700 if the token is already in use, the
// client then makes another), OwnerResetVerify (built-in token) -> a new guest's OwnerAuthenticationUserData,
// OwnerResetDone (built-in token). InitialSetupScene resumes an interrupted reset by repeating Verify,
// so Verify returns the same guest again. The old account is kept (flagged, shown on the admin page,
// which can delete it); its transfer code stops working (19102).
//
// BirthdayRegister {birthday} stores OwnerUserData.birthday once (27000 on a second try). The client sends
// it only from ShopPaymentFlowTask (real-money purchase), which stays unreachable.

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strings"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

const (
	ErrTransferCodeVerificationFailed   = 19100
	ErrTransferCodeNotExists            = 19101
	ErrTransferCodeDisabledAtOwnerReset = 19102
	ErrBirthdayDuplicateRegistration    = 27000
	ErrOwnerResetPrepareTokenRepeated   = 49700
	ErrOwnerResetVerifyConditionNg      = 49710

	transferClass = "TransferUserData"

	// App.TransferState
	transferStateWaiting   = 1
	transferStateVerifying = 2
	transferStateCompleted = 3

	platformGoogleAndroid = 4

	transferCodeLetters = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // no 0/O, 1/I
	transferCodeLength  = 12
	// App.TransferConst: 4 to 20 characters, letters and digits only (the client checks it too).
	transferPasswordMin = 4
	transferPasswordMax = 20
)

func init() {
	handlers["TransferCodeIssue"] = handleTransferCodeIssue
	handlers["TransferOwnerFetch"] = handleTransferOwnerFetch
	handlers["TransferCodeVerify"] = handleTransferCodeVerify
	handlers["TransferCodeConsume"] = handleTransferCodeConsume
	handlers["OwnerResetPrepare"] = handleOwnerResetPrepare
	handlers["OwnerResetVerify"] = handleOwnerResetVerify
	handlers["OwnerResetDone"] = handleOwnerResetDone
	handlers["BirthdayRegister"] = handleBirthdayRegister
}

// ownerAuth is OwnerAuthenticationUserData as OwnerStartup, TransferCodeVerify and OwnerResetVerify
// send it (cipherToken as a hex string: the extract functions convert it).
func ownerAuth(u *store.User) msgpack.Map {
	return msgpack.Map{{Key: "data", Value: msgpack.Map{
		{Key: "ownerUniqueId", Value: u.OwnerUniqueID},
		{Key: "dmmOwnerId", Value: ""},
		{Key: "userSignatureId", Value: u.UserSignatureID},
		{Key: "cipherToken", Value: u.CipherToken},
		{Key: "loginSessionToken", Value: u.LoginSessionToken},
		{Key: "dmmAccountLinkCount", Value: 0},
	}}}
}

func (c *call) bin(key string) []byte {
	switch v := c.reqValue(key).(type) {
	case []byte:
		return v
	case string:
		return []byte(v)
	}
	return nil
}

func (c *call) reqValue(key string) any {
	v, _ := c.req.Get(key)
	return v
}

// normalizeTransferCode accepts lower case, spaces and hyphens.
func normalizeTransferCode(code string) string {
	return strings.NewReplacer(" ", "", "-", "", "　", "").Replace(strings.ToUpper(strings.TrimSpace(code)))
}

func transferPasswordHash(code, password string) string {
	h := sha256.Sum256([]byte("barcarolle-rev transfer\x00" + code + "\x00" + password))
	return hex.EncodeToString(h[:])
}

func transferPasswordOK(pw string) bool {
	if len(pw) < transferPasswordMin || len(pw) > transferPasswordMax {
		return false
	}
	for _, r := range pw {
		if !('0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z') {
			return false
		}
	}
	return true
}

func newTransferCode() string {
	b := make([]byte, transferCodeLength)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = transferCodeLetters[int(b[i])%len(transferCodeLetters)] // 256 % 32 == 0: unbiased
	}
	return string(b)
}

// findTransfer returns the account whose transfer record holds code (users from s.store.Users(),
// taken before any store lock).
func (s *Server) findTransfer(users []*store.User, code string) (*store.User, store.Record) {
	var fu *store.User
	var fr store.Record
	if code == "" {
		return nil, nil
	}
	s.store.View(func() {
		for _, u := range users {
			if r := u.First(transferClass); r != nil && fmt.Sprint(r["transferCode"]) == code {
				fu, fr = u, r
				return
			}
		}
	})
	return fu, fr
}

// checkTransfer finds the account for a code and password that can still be transferred. Wrong
// code and wrong password both answer 19100, which the title screen shows as "input wrong".
func (s *Server) checkTransfer(c *call) (*store.User, store.Record, int) {
	code := normalizeTransferCode(c.str("transferCode"))
	u, r := s.findTransfer(s.store.Users(), code)
	if u == nil {
		c.note = "unknown code"
		return nil, nil, ErrTransferCodeVerificationFailed
	}
	var code2 int
	s.store.View(func() {
		state := num(r["transferState"])
		switch {
		case u.ResetAt != 0:
			c.note, code2 = fmt.Sprintf("owner %d was reset", u.OwnerUniqueID), ErrTransferCodeDisabledAtOwnerReset
		case state != transferStateWaiting && state != transferStateVerifying:
			c.note, code2 = fmt.Sprintf("owner %d: code state %d", u.OwnerUniqueID, state), ErrTransferCodeVerificationFailed
		case subtle.ConstantTimeCompare([]byte(fmt.Sprint(r["passwordHashBinary"])),
			[]byte(transferPasswordHash(code, c.str("password")))) != 1:
			c.note, code2 = fmt.Sprintf("owner %d: wrong password", u.OwnerUniqueID), ErrTransferCodeVerificationFailed
		}
	})
	if code2 != ErrNone {
		return nil, nil, code2
	}
	return u, r, ErrNone
}

// TransferCodeIssue {password}: a new code for the caller (replacing any earlier one), state Waiting.
func handleTransferCodeIssue(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	if _, err := s.issueTransferCode(u, c.str("password")); err != nil {
		c.note = err.Error()
		return nil, ErrTransferCodeVerificationFailed
	}
	c.note = fmt.Sprintf("owner %d: code issued", u.OwnerUniqueID)
	return msgpack.Map{}, ErrNone
}

// issueTransferCode gives u a new transfer code (state Waiting) for password. Also used by the admin
// page: v1.23.0's header menu has no transfer-code entry (s_MenuDataArray lists 11 menus, not
// PopupId.PassingCode), so the game itself can't issue one. Takes the store lock: call it outside
// s.update.
func (s *Server) issueTransferCode(u *store.User, pw string) (string, error) {
	if !transferPasswordOK(pw) {
		return "", fmt.Errorf("password refused: %d characters (4 to 20 letters and digits)", len(pw))
	}
	users := s.store.Users()
	var tc string
	for {
		tc = newTransferCode()
		if fu, _ := s.findTransfer(users, tc); fu == nil {
			break
		}
	}
	err := s.store.Update(func() error {
		r := u.First(transferClass)
		if r == nil {
			r = s.schemas.singleton(transferClass, u)
			r["transferUniqueId"] = u.NewID(transferClass)
			u.Add(transferClass, r)
		}
		r["ownerUniqueId"] = u.OwnerUniqueID
		r["transferCode"] = tc
		r["passwordHashBinary"] = transferPasswordHash(tc, pw)
		r["transferState"] = transferStateWaiting
		r["originPlatformType"] = platformGoogleAndroid
		r["originDmmOwnerId"] = ""
		return nil
	})
	return tc, err
}

// TransferOwnerFetch {transferCode, password} (no session): whose account the code moves.
func handleTransferOwnerFetch(s *Server, c *call) (any, int) {
	u, _, code := s.checkTransfer(c)
	if u == nil {
		return nil, code
	}
	c.note = fmt.Sprintf("code of owner %d", u.OwnerUniqueID)
	return msgpack.Map{
		{Key: "originOwnerUniqueId", Value: u.OwnerUniqueID},
		{Key: "originPlatformType", Value: platformGoogleAndroid},
		{Key: "originDmmOwnerId", Value: ""},
		{Key: "dmmAccountLinkCount", Value: 0},
	}, ErrNone
}

// TransferCodeVerify {transferCode, password, oldOwnerUniqueId?}: the account's sign-in for the new device.
func handleTransferCodeVerify(s *Server, c *call) (any, int) {
	u, r, code := s.checkTransfer(c)
	if u == nil {
		return nil, code
	}
	var reply msgpack.Map
	code = s.update(c, func() int {
		if num(r["transferState"]) == transferStateWaiting {
			u.NewCredentials()
			r["transferState"] = transferStateVerifying
			c.note = fmt.Sprintf("owner %d moves to this device (old device signed out)", u.OwnerUniqueID)
		} else {
			c.note = fmt.Sprintf("owner %d: verify repeated", u.OwnerUniqueID)
		}
		reply = ownerAuth(u)
		return ErrNone
	})
	if old, ok := c.int("oldOwnerUniqueId"); ok && old != 0 {
		c.note += fmt.Sprintf("; device was owner %d", old)
	}
	return reply, code
}

// TransferCodeConsume {transferCode} (sealed with the new token): the transfer is complete.
func handleTransferCodeConsume(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	tc := normalizeTransferCode(c.str("transferCode"))
	code = s.update(c, func() int {
		r := u.First(transferClass)
		if r == nil || fmt.Sprint(r["transferCode"]) != tc {
			c.note = fmt.Sprintf("owner %d: not this owner's code", u.OwnerUniqueID)
			return ErrTransferCodeNotExists
		}
		r["transferState"] = transferStateCompleted
		c.note = fmt.Sprintf("owner %d: transfer complete", u.OwnerUniqueID)
		return ErrNone
	})
	return msgpack.Map{}, code
}

// findResetToken returns the account with this pending (or finished) owner reset token.
func (s *Server) findResetToken(tok string) *store.User {
	if tok == "" {
		return nil
	}
	users := s.store.Users()
	var found *store.User
	s.store.View(func() {
		for _, u := range users {
			if u.ResetToken == tok {
				found = u
				return
			}
		}
	})
	return found
}

// OwnerResetPrepare {encodedToken} (owner's token): remember the device's reset token.
func handleOwnerResetPrepare(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	tok := hex.EncodeToString(c.bin("encodedToken"))
	if tok == "" {
		return nil, ErrOwnerResetVerifyConditionNg
	}
	if other := s.findResetToken(tok); other != nil && other != u {
		c.note = "token in use"
		return nil, ErrOwnerResetPrepareTokenRepeated
	}
	code = s.update(c, func() int {
		u.ResetToken, u.ResetNewOwner = tok, 0
		return ErrNone
	})
	c.note = fmt.Sprintf("owner %d: reset prepared", u.OwnerUniqueID)
	return msgpack.Map{}, code
}

// OwnerResetVerify {encodedToken} (no session): a new guest for the device (the same one on a retry).
func handleOwnerResetVerify(s *Server, c *call) (any, int) {
	old := s.findResetToken(hex.EncodeToString(c.bin("encodedToken")))
	if old == nil {
		c.note = "unknown token"
		return nil, ErrOwnerResetVerifyConditionNg
	}
	var prev int
	s.store.View(func() { prev = old.ResetNewOwner })
	if prev != 0 {
		if nu := s.store.ByOwner(prev); nu != nil {
			c.note = fmt.Sprintf("owner %d reset: guest %d again", old.OwnerUniqueID, prev)
			return ownerAuth(nu), ErrNone
		}
	}
	now := s.cfg.Now().Unix()
	nu, err := s.store.Create(now, func(u *store.User) { s.seedStarter(u, now) })
	if err != nil {
		c.note = "create user: " + err.Error()
		return nil, ErrDbConnectFailed
	}
	code := s.update(c, func() int {
		old.ResetNewOwner = nu.OwnerUniqueID
		return ErrNone
	})
	c.note = fmt.Sprintf("owner %d reset: new guest %d", old.OwnerUniqueID, nu.OwnerUniqueID)
	return ownerAuth(nu), code
}

// OwnerResetDone {encodedToken} (no session): the old account is set aside (kept, flagged).
func handleOwnerResetDone(s *Server, c *call) (any, int) {
	old := s.findResetToken(hex.EncodeToString(c.bin("encodedToken")))
	if old == nil {
		c.note = "unknown token (already done?)"
		return msgpack.Map{}, ErrNone
	}
	now := s.cfg.Now().Unix()
	code := s.update(c, func() int {
		old.ResetToken, old.ResetAt = "", now
		return ErrNone
	})
	c.note = fmt.Sprintf("owner %d reset done (account kept)", old.OwnerUniqueID)
	return msgpack.Map{}, code
}

// BirthdayRegister {birthday}: App.Birthday's rawValue, stored once.
func handleBirthdayRegister(s *Server, c *call) (any, int) {
	u, code := c.reqUser()
	if u == nil {
		return nil, code
	}
	b, _ := c.int("birthday")
	code = s.update(c, func() int {
		o := u.First("OwnerUserData")
		if o == nil {
			return ErrDbConnectFailed
		}
		if num(o["birthday"]) != 0 {
			return ErrBirthdayDuplicateRegistration
		}
		o["birthday"] = b
		return ErrNone
	})
	c.note = fmt.Sprintf("birthday %d", b)
	return msgpack.Map{}, code
}
