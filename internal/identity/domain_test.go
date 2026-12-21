// 用途：驗證角色資料、輸入正規化、建立訪客與封禁資格等不依賴資料庫的規則。

package identity

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestNewProfile_AcceptsBoundariesAndTrims(t *testing.T) {
	cases := map[string]struct {
		name  string
		job   int16
		level int
		want  profile
	}{
		"beginner job and level 1": {"阿明", 0, 1, profile{name: "阿明", jobClassID: 0, level: 1}},
		"max level":                {"阿明", 112, 200, profile{name: "阿明", jobClassID: 112, level: 200}},
		"20 characters":            {strings.Repeat("名", 20), 100, 30, profile{name: strings.Repeat("名", 20), jobClassID: 100, level: 30}},
		"surrounding spaces":       {"  阿明  ", 100, 30, profile{name: "阿明", jobClassID: 100, level: 30}},
		"html kept as text":        {"<b>阿明</b>", 100, 30, profile{name: "<b>阿明</b>", jobClassID: 100, level: 30}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := newProfile(tc.name, tc.job, tc.level)

			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestNewProfile_RejectsInvalidValues(t *testing.T) {
	cases := map[string]struct {
		name  string
		job   int16
		level int
		field string
	}{
		"empty name":         {"", 100, 30, "name"},
		"blank name":         {"   ", 100, 30, "name"},
		"21 characters":      {strings.Repeat("名", 21), 100, 30, "name"},
		"length before trim": {" " + strings.Repeat("名", 20), 100, 30, "name"},
		"negative job class": {"阿明", -1, 30, "job_class_id"},
		"level 0":            {"阿明", 100, 0, "level"},
		"level 201":          {"阿明", 100, 201, "level"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := newProfile(tc.name, tc.job, tc.level)

			testkit.RequireCode(t, err, ErrProfileInvalid.Code)
			ae, _ := apperr.As(err)
			require.Len(t, ae.Fields, 1)
			require.Equal(t, tc.field, ae.Fields[0].Field)
		})
	}
}

func TestCanCreateGuest(t *testing.T) {
	id := uuid.MustParse("01938a4e-0000-7000-8000-000000000001")
	cases := map[string]struct {
		p       principal.Principal
		allowed bool
	}{
		"anonymous": {principal.Principal{}, true},
		"guest":     {principal.Principal{AccountID: id, Kind: principal.KindGuest, SessionID: id}, false},
		"member":    {principal.Principal{AccountID: id, Kind: principal.KindMember, SessionID: id}, false},
		"admin":     {principal.Principal{AccountID: id, Kind: principal.KindMember, IsAdmin: true, SessionID: id}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := canCreateGuest(tc.p)

			if tc.allowed {
				require.NoError(t, err)
				return
			}
			testkit.RequireCode(t, err, ErrAlreadyAuthenticated.Code)
		})
	}
}

func TestCanUseSystemAdmin(t *testing.T) {
	require.NoError(t, canUseSystemAdmin(systemAdminFacts{kind: principal.KindMember, isAdmin: true}))
	for name, facts := range map[string]systemAdminFacts{
		"匿名":    {},
		"訪客":    {kind: principal.KindGuest, isAdmin: true},
		"一般會員":  {kind: principal.KindMember},
		"已合併":   {kind: principal.KindMember, isAdmin: true, merged: true},
		"有 PIN": {kind: principal.KindMember, isAdmin: true, hasPIN: true},
		"有玩家資料": {kind: principal.KindMember, isAdmin: true, hasPlayerIdentity: true},
	} {
		t.Run(name, func(t *testing.T) {
			testkit.RequireCode(t, canUseSystemAdmin(facts), apperr.ErrAdminRequired.Code)
		})
	}
}

func TestCanBan(t *testing.T) {
	for _, tc := range []struct {
		name          string
		actor         principal.Principal
		targetIsAdmin bool
		wantCode      string
	}{
		{"匿名", principal.Principal{}, false, apperr.ErrAdminRequired.Code},
		{"訪客", principal.Principal{Kind: principal.KindGuest}, false, apperr.ErrAdminRequired.Code},
		{"訪客不能只靠管理標記授權", principal.Principal{Kind: principal.KindGuest, IsAdmin: true}, false, apperr.ErrAdminRequired.Code},
		{"一般會員", principal.Principal{Kind: principal.KindMember}, false, apperr.ErrAdminRequired.Code},
		{"一般會員無法辨認目標職權", principal.Principal{Kind: principal.KindMember}, true, apperr.ErrAdminRequired.Code},
		{"管理員", principal.Principal{Kind: principal.KindMember, IsAdmin: true}, false, ""},
		{"受保護的管理員", principal.Principal{Kind: principal.KindMember, IsAdmin: true}, true, ErrBanAdminProtected.Code},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := canBan(tc.actor, tc.targetIsAdmin)
			if tc.wantCode == "" {
				require.NoError(t, err)
				return
			}
			testkit.RequireCode(t, err, tc.wantCode)
		})
	}
}

func TestTruncateUserAgent(t *testing.T) {
	require.Nil(t, truncateUserAgent(""))
	require.Equal(t, "curl/8", *truncateUserAgent("curl/8"))
	long := strings.Repeat("瀏", maxUserAgent+10)
	require.Equal(t, maxUserAgent, len([]rune(*truncateUserAgent(long))))
}

func TestNormalizeCode_AcceptsAndNormalizes(t *testing.T) {
	cases := map[string]string{
		"1":          "1",
		"a":          "A",
		"ab12":       "AB12",
		"  ab12cd  ": "AB12CD",
		"AbCdEf12":   "ABCDEF12",
	}
	for raw, want := range cases {
		t.Run(raw, func(t *testing.T) {
			got, err := NormalizeCode(raw)
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}

func TestNormalizeCode_RejectsInvalid(t *testing.T) {
	for name, raw := range map[string]string{
		"empty":           "",
		"blank":           "   ",
		"too long":        "ABCDEFGHI",
		"fullwidth latin": "ＡＢＣＤ",
		"fullwidth digit": "１２３４",
		"hyphen":          "AB-12",
		"inner space":     "AB 12",
		"long s":          "ſ123",
		"kelvin sign":     "K123",
		"non ascii":       "阿明",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NormalizeCode(raw)
			testkit.RequireCode(t, err, ErrCodeInvalid.Code)
			ae, _ := apperr.As(err)
			require.Len(t, ae.Fields, 1)
			require.Equal(t, "code", ae.Fields[0].Field)
		})
	}
}

func TestNormalizePlayerCode(t *testing.T) {
	for raw, want := range map[string]string{
		"abcXYZ":      "ABCXYZ",
		"00001234":    "00001234",
		"\t ab12cd\n": "AB12CD",
		"　aB3dE67F　":  "AB3DE67F",
	} {
		got, err := normalizePlayerCode(raw)
		require.NoError(t, err, raw)
		require.Equal(t, want, got)
	}
	for _, raw := range []string{"", " ", "12345", "123456789", "ＡＢＣ１２３", "A B123", "A-1234", "ſ12345", "K12345", "ı12345"} {
		_, err := normalizePlayerCode(raw)
		testkit.RequireCode(t, err, "IDENTITY_PLAYER_CODE_INVALID")
		ae, _ := apperr.As(err)
		require.Len(t, ae.Fields, 1)
		require.Equal(t, "player_code", ae.Fields[0].Field)
	}
}

func TestValidatePIN(t *testing.T) {
	for _, valid := range []string{"0000", "1234", "12345", "999999"} {
		require.NoError(t, validatePIN(valid), valid)
	}
	for name, bad := range map[string]string{
		"empty":     "",
		"too short": "123",
		"too long":  "1234567",
		"spaces":    " 1234",
		"letters":   "12ab",
		"fullwidth": "１２３４",
	} {
		t.Run(name, func(t *testing.T) {
			err := validatePIN(bad)
			testkit.RequireCode(t, err, ErrPINInvalid.Code)
			ae, _ := apperr.As(err)
			require.Len(t, ae.Fields, 1)
			require.Equal(t, "pin", ae.Fields[0].Field)
		})
	}
}

func TestValidateRequiredProfile_CollectsMissingAndInvalidFields(t *testing.T) {
	_, err := validateRequiredProfile(nil, nil, nil)
	testkit.RequireCode(t, err, ErrProfileInvalid.Code)
	ae, _ := apperr.As(err)
	require.Len(t, ae.Fields, 3)

	name := "阿明"
	job := int16(-1)
	lvl := 201
	_, err = validateRequiredProfile(&name, &job, &lvl)
	testkit.RequireCode(t, err, ErrProfileInvalid.Code)
	ae, _ = apperr.As(err)
	require.Len(t, ae.Fields, 2)
}

func TestQuickLoginPolicies(t *testing.T) {
	require.NoError(t, canLoginWithPIN(true))
	testkit.RequireCode(t, canLoginWithPIN(false), ErrDiscordOnly.Code)

	require.NoError(t, canUseAccountForLogin(false))
	testkit.RequireCode(t, canUseAccountForLogin(true), ErrAccountBanned.Code)

	require.NoError(t, canLoginWithCharacter(false))
	testkit.RequireCode(t, canLoginWithCharacter(true), ErrCharacterUnavailable.Code)

	require.True(t, canUpgradeGuestAccount(principal.KindGuest, false))
	require.False(t, canUpgradeGuestAccount(principal.KindGuest, true))
	require.False(t, canUpgradeGuestAccount(principal.KindMember, false))
}

// newProfile 讓表格測試以值傳入三個必填欄位。
func newProfile(name string, jobClassID int16, lvl int) (profile, error) {
	return validateRequiredProfile(&name, &jobClassID, &lvl)
}

func TestValidateCharacterPatch_AcceptsOmittedAndValidFields(t *testing.T) {
	empty, err := validateCharacterPatch(
		opt.Absent[string](), opt.Absent[string](), opt.Absent[string](), opt.Absent[int16](), opt.Absent[int](), opt.Absent[bool](),
	)
	require.NoError(t, err)
	require.False(t, empty.name.IsSet())
	require.False(t, empty.code.IsSet())
	require.False(t, empty.playerCode.IsSet())
	require.False(t, empty.jobClassID.IsSet())
	require.False(t, empty.level.IsSet())
	require.False(t, empty.isActive.IsSet())

	full, err := validateCharacterPatch(
		opt.Of("  新名字  "), opt.Of(" ab12 "), opt.Of(" xyz789 "), opt.Of[int16](0), opt.Of(200), opt.Of(false),
	)
	require.NoError(t, err)
	name, ok := full.name.Value()
	require.True(t, ok)
	require.Equal(t, "新名字", name)
	code, ok := full.code.Value()
	require.True(t, ok)
	require.Equal(t, "AB12", code)
	playerCode, ok := full.playerCode.Value()
	require.True(t, ok)
	require.Equal(t, "XYZ789", playerCode)
	job, ok := full.jobClassID.Value()
	require.True(t, ok)
	require.Equal(t, int16(0), job)
	lvl, ok := full.level.Value()
	require.True(t, ok)
	require.Equal(t, int16(200), lvl)
	active, ok := full.isActive.Value()
	require.True(t, ok)
	require.False(t, active)
}

func TestValidateCharacterPatch_RejectsNullAndInvalidValues(t *testing.T) {
	cases := map[string]struct {
		name     opt.Optional[string]
		code     opt.Optional[string]
		job      opt.Optional[int16]
		level    opt.Optional[int]
		isActive opt.Optional[bool]
		wantCode string
		field    string
	}{
		"null name":      {name: opt.Null[string](), wantCode: ErrProfileInvalid.Code, field: "name"},
		"blank name":     {name: opt.Of("   "), wantCode: ErrProfileInvalid.Code, field: "name"},
		"long name":      {name: opt.Of(strings.Repeat("名", 21)), wantCode: ErrProfileInvalid.Code, field: "name"},
		"null job":       {job: opt.Null[int16](), wantCode: ErrProfileInvalid.Code, field: "job_class_id"},
		"negative job":   {job: opt.Of[int16](-1), wantCode: ErrProfileInvalid.Code, field: "job_class_id"},
		"null level":     {level: opt.Null[int](), wantCode: ErrProfileInvalid.Code, field: "level"},
		"level 0":        {level: opt.Of(0), wantCode: ErrProfileInvalid.Code, field: "level"},
		"level 201":      {level: opt.Of(201), wantCode: ErrProfileInvalid.Code, field: "level"},
		"null is_active": {isActive: opt.Null[bool](), wantCode: ErrProfileInvalid.Code, field: "is_active"},
		"null code":      {code: opt.Null[string](), wantCode: ErrCodeInvalid.Code, field: "code"},
		"invalid code":   {code: opt.Of("AB-1"), wantCode: ErrCodeInvalid.Code, field: "code"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := validateCharacterPatch(tc.name, tc.code, opt.Absent[string](), tc.job, tc.level, tc.isActive)
			testkit.RequireCode(t, err, tc.wantCode)
			ae, _ := apperr.As(err)
			require.Len(t, ae.Fields, 1)
			require.Equal(t, tc.field, ae.Fields[0].Field)
		})
	}
}

func TestCharacterAndPINPolicies(t *testing.T) {
	roles := map[string]struct {
		kind    principal.Kind
		isAdmin bool
		allowed bool
	}{
		"anonymous": {kind: principal.KindAnonymous, allowed: false},
		"guest":     {kind: principal.KindGuest, allowed: false},
		"member":    {kind: principal.KindMember, allowed: true},
		"admin":     {kind: principal.KindMember, isAdmin: true, allowed: true},
	}
	for name, tc := range roles {
		t.Run("manage/"+name, func(t *testing.T) {
			err := canManageMemberCharacters(tc.kind)
			if tc.allowed {
				require.NoError(t, err)
			} else {
				testkit.RequireCode(t, err, apperr.ErrMemberRequired.Code)
			}
		})
		t.Run("pin/"+name, func(t *testing.T) {
			err := canUpdatePIN(tc.kind)
			if tc.allowed {
				require.NoError(t, err)
			} else {
				testkit.RequireCode(t, err, apperr.ErrMemberRequired.Code)
			}
		})
	}

	require.NoError(t, canUpdateCharacterFields(principal.KindGuest, false, false))
	testkit.RequireCode(t, canUpdateCharacterFields(principal.KindGuest, true, false), apperr.ErrMemberRequired.Code)
	testkit.RequireCode(t, canUpdateCharacterFields(principal.KindGuest, false, true), apperr.ErrMemberRequired.Code)
	require.NoError(t, canUpdateCharacterFields(principal.KindMember, true, true))

	require.NoError(t, canDeactivateCharacter(false, 2))
	require.NoError(t, canDeactivateCharacter(true, 0))
	testkit.RequireCode(t, canDeactivateCharacter(true, 1), ErrPrimaryCharacterProtected.Code)

	require.NoError(t, canSelectCharacter(false))
	testkit.RequireCode(t, canSelectCharacter(true), ErrCharacterUnavailable.Code)
}

func TestParseQuickLoginIntent(t *testing.T) {
	for raw, want := range map[string]QuickLoginIntent{"register": QuickLoginIntentRegister, "login": QuickLoginIntentLogin} {
		got, err := ParseQuickLoginIntent(raw)
		require.NoError(t, err)
		require.Equal(t, want, got)
		require.True(t, got.Valid())
	}
	for _, raw := range []string{"", "LOGIN", " register", "link"} {
		_, err := ParseQuickLoginIntent(raw)
		testkit.RequireCode(t, err, apperr.CodeRequestValidationFailed)
		require.False(t, QuickLoginIntent(raw).Valid())
	}
}

func TestQuickLoginIntent_Resolution(t *testing.T) {
	name, job, level := "玩家", int16(0), 1
	legacy := QuickLoginInput{Name: &name, JobClassID: &job, Level: &level}
	got, err := legacy.resolvedIntent()
	require.NoError(t, err)
	require.Equal(t, QuickLoginIntentRegister, got)
	legacy.Intent = opt.Of(QuickLoginIntentLogin)
	got, err = legacy.resolvedIntent()
	require.NoError(t, err)
	require.Equal(t, QuickLoginIntentLogin, got)

	for _, in := range []QuickLoginInput{
		{}, {Name: &name, JobClassID: &job}, {Name: &name, Level: &level}, {JobClassID: &job, Level: &level},
	} {
		got, err = in.resolvedIntent()
		require.NoError(t, err)
		require.Empty(t, got, "舊版只有部分角色資料時保留原流程")
		in.Intent = opt.Of(QuickLoginIntentRegister)
		got, err = in.resolvedIntent()
		require.NoError(t, err)
		require.Equal(t, QuickLoginIntentRegister, got)
	}
	for _, invalid := range []opt.Optional[QuickLoginIntent]{
		opt.Null[QuickLoginIntent](), opt.Of(QuickLoginIntent("")), opt.Of(QuickLoginIntent("REGISTER")),
	} {
		legacy.Intent = invalid
		_, err = legacy.resolvedIntent()
		testkit.RequireCode(t, err, apperr.CodeRequestValidationFailed)
	}
}

func TestParseDiscordIntent(t *testing.T) {
	got, err := ParseDiscordIntent("login")
	require.NoError(t, err)
	require.Equal(t, DiscordIntentLogin, got)
	require.True(t, got.Valid())

	got, err = ParseDiscordIntent("link")
	require.NoError(t, err)
	require.Equal(t, DiscordIntentLink, got)
	require.True(t, got.Valid())

	for _, bad := range []string{"", "LOGIN", "register"} {
		_, err := ParseDiscordIntent(bad)
		testkit.RequireCode(t, err, ErrOAuthIntentInvalid.Code)
		ae, _ := apperr.As(err)
		require.Len(t, ae.Fields, 1)
		require.Equal(t, "intent", ae.Fields[0].Field)
	}
}

func TestDiscordLinkPolicies(t *testing.T) {
	id := uuid.MustParse("01938a4e-0000-7000-8000-000000000001")
	roles := map[string]struct {
		p         principal.Principal
		allowLink bool
		linkCode  string
	}{
		"anonymous": {p: principal.Principal{}, allowLink: false, linkCode: apperr.CodeAccessSessionRequired},
		"guest":     {p: principal.Principal{AccountID: id, Kind: principal.KindGuest, SessionID: id}, allowLink: false, linkCode: apperr.CodeAccessMemberRequired},
		"member":    {p: principal.Principal{AccountID: id, Kind: principal.KindMember, SessionID: id}, allowLink: true},
		"admin":     {p: principal.Principal{AccountID: id, Kind: principal.KindMember, IsAdmin: true, SessionID: id}, allowLink: true},
	}
	for name, tc := range roles {
		t.Run("authorize_login/"+name, func(t *testing.T) {
			require.NoError(t, canStartDiscordAuthorize(tc.p, DiscordIntentLogin))
		})
		t.Run("authorize_link/"+name, func(t *testing.T) {
			err := canStartDiscordAuthorize(tc.p, DiscordIntentLink)
			if tc.allowLink {
				require.NoError(t, err)
			} else {
				testkit.RequireCode(t, err, tc.linkCode)
			}
		})
		t.Run("link/"+name, func(t *testing.T) {
			err := canLinkDiscord(tc.p.Kind)
			if tc.allowLink {
				require.NoError(t, err)
			} else {
				testkit.RequireCode(t, err, apperr.ErrMemberRequired.Code)
			}
		})
	}

	require.NoError(t, canUnlinkDiscord(principal.KindMember, true, 1))
	testkit.RequireCode(t, canUnlinkDiscord(principal.KindGuest, true, 1), apperr.ErrMemberRequired.Code)
	testkit.RequireCode(t, canUnlinkDiscord(principal.KindMember, false, 1), ErrLastLoginMethod.Code)
	testkit.RequireCode(t, canUnlinkDiscord(principal.KindMember, true, 0), ErrLastLoginMethod.Code)
}

func TestCanUseDevSessions(t *testing.T) {
	require.NoError(t, canUseDevSessions(true))
	testkit.RequireCode(t, canUseDevSessions(false), apperr.CodeRequestNotFound)
}

func TestValidateDevProfile(t *testing.T) {
	prof, err := validateDevProfile("DEV1", nil, nil, nil)
	require.NoError(t, err)
	require.Equal(t, profile{name: "DEV1", jobClassID: devDefaultJobClassID, level: devDefaultLevel}, prof)

	customName := "  測試勇者  "
	customJob := int16(112)
	customLevel := 180
	prof, err = validateDevProfile("DEV1", &customName, &customJob, &customLevel)
	require.NoError(t, err)
	require.Equal(t, profile{name: "測試勇者", jobClassID: 112, level: 180}, prof)

	blankName := "   "
	badJob := int16(-1)
	badLevel := 201
	_, err = validateDevProfile("DEV1", &blankName, &badJob, &badLevel)
	testkit.RequireCode(t, err, ErrProfileInvalid.Code)
	ae, _ := apperr.As(err)
	require.Len(t, ae.Fields, 3)
}

func TestDefaultDemoAccounts_ValidAndCoversAllKinds(t *testing.T) {
	accounts := DefaultDemoAccounts()
	validated, err := validateDemoAccounts(accounts)
	require.NoError(t, err)
	require.Len(t, validated, 3)

	var admins, members, guests int
	for _, a := range validated {
		switch {
		case a.kind == principal.KindMember && a.isAdmin:
			admins++
		case a.kind == principal.KindMember:
			members++
		case a.kind == principal.KindGuest:
			guests++
		}
	}
	require.Equal(t, 1, admins)
	require.Equal(t, 1, members)
	require.Equal(t, 1, guests)
}

func TestValidateDemoAccounts_RejectsInvalidConfigs(t *testing.T) {
	base := DefaultDemoAccounts()

	cases := map[string]func([]DemoAccount) []DemoAccount{
		"empty list": func([]DemoAccount) []DemoAccount { return nil },
		"nil account id": func(in []DemoAccount) []DemoAccount {
			in[0].ID = uuid.Nil
			return in
		},
		"duplicate account id": func(in []DemoAccount) []DemoAccount {
			in[1].ID = in[0].ID
			return in
		},
		"invalid kind": func(in []DemoAccount) []DemoAccount {
			in[0].Kind = principal.KindAnonymous
			return in
		},
		"guest cannot be admin": func(in []DemoAccount) []DemoAccount {
			in[2].IsAdmin = true
			return in
		},
		"guest cannot have pin": func(in []DemoAccount) []DemoAccount {
			in[2].PIN = "1234"
			return in
		},
		"guest cannot have code": func(in []DemoAccount) []DemoAccount {
			in[2].Characters[0].Code = "GUEST1"
			return in
		},
		"guest must have one character": func(in []DemoAccount) []DemoAccount {
			in[2].Characters = append(in[2].Characters, DemoCharacter{
				ID: uuid.MustParse("01900000-0000-7000-8000-000000000299"), Name: "第二隻", JobClassID: 0, Level: 1, IsPrimary: false,
			})
			return in
		},
		"member invalid pin": func(in []DemoAccount) []DemoAccount {
			in[0].PIN = "12"
			return in
		},
		"member duplicate code": func(in []DemoAccount) []DemoAccount {
			in[1].Characters[0].Code = " admin01 "
			return in
		},
		"member missing primary": func(in []DemoAccount) []DemoAccount {
			in[0].Characters[0].IsPrimary = false
			return in
		},
		"duplicate character id": func(in []DemoAccount) []DemoAccount {
			in[1].Characters[0].ID = in[0].Characters[0].ID
			return in
		},
	}

	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cp := make([]DemoAccount, len(base))
			for i, a := range base {
				chars := make([]DemoCharacter, len(a.Characters))
				copy(chars, a.Characters)
				a.Characters = chars
				cp[i] = a
			}
			_, err := validateDemoAccounts(mutate(cp))
			require.Error(t, err)
		})
	}
}

func TestValidateAvatarURL(t *testing.T) {
	require.NoError(t, validateAvatarURL("https://img.example/a.png"))
	require.NoError(t, validateAvatarURL("https://img.example/"+strings.Repeat("圖", 512-len("https://img.example/"))))

	cases := map[string]struct {
		raw       string
		fieldCode string
	}{
		"513 characters": {"https://img.example/" + strings.Repeat("圖", 513-len("https://img.example/")), ErrProfileInvalid.Code},
		"plain http":     {"http://img.example/a.png", "MEDIA_IMAGE_UNREADABLE"},
		"empty":          {"", "MEDIA_IMAGE_UNREADABLE"},
		"credentials":    {"https://user:pass@img.example/a.png", "MEDIA_IMAGE_UNREADABLE"},
		"space":          {"https://img.example/a b.png", "MEDIA_IMAGE_UNREADABLE"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := validateAvatarURL(tc.raw)

			testkit.RequireCode(t, err, ErrProfileInvalid.Code)
			ae, _ := apperr.As(err)
			require.Len(t, ae.Fields, 1)
			require.Equal(t, "avatar_url", ae.Fields[0].Field)
			require.Equal(t, tc.fieldCode, ae.Fields[0].Code)
		})
	}
}
