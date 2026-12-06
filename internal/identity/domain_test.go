// 用途：identity 純規則的單元測試（不需要資料庫）：角色顯示資料的檢查與正規化、建立訪客的資格。

package identity

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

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
