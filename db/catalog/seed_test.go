// 用途：參照資料 JSON 的單元測試（不需要資料庫）：驗證內嵌資料能解析並通過檢查，
// 缺檔或格式錯誤時回傳錯誤。

package catalogdata_test

import (
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-backend/db/catalog"
)

func TestLoad_EmbeddedDataIsValid(t *testing.T) {
	s, err := catalogdata.Load()

	require.NoError(t, err)
	require.NoError(t, s.Validate())
	// 驗證內嵌參照資料的預期筆數；增補參照資料時同步更新這裡
	require.Len(t, s.JobClasses, 48)
	require.Len(t, s.Maps, 828)
	require.Len(t, s.RaidTargets, 17)
	require.Equal(t, int32(1001), s.Maps[0].ID)
}

func TestParse_RejectsMissingOrBrokenFiles(t *testing.T) {
	_, err := catalogdata.Parse(fstest.MapFS{})
	require.ErrorContains(t, err, "job_classes.json")

	_, err = catalogdata.Parse(fstest.MapFS{
		"job_classes.json":  {Data: []byte(`[]`)},
		"maps.json":         {Data: []byte(`{`)},
		"raid_targets.json": {Data: []byte(`[]`)},
	})
	require.ErrorContains(t, err, "maps.json")
}
