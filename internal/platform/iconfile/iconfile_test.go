// 用途：驗證上傳圖示的實際格式、容量、尺寸與損壞內容。

package iconfile

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

func TestPrepareSaturatedAndCancelled(t *testing.T) {
	// 占用解碼器，讓其餘請求只能等候或被拒絕。
	decodeSlot <- struct{}{}
	defer func() { <-decodeSlot }()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	raw := "UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA=="
	done := make(chan error, 5)
	for range 5 {
		go func() {
			_, err := Prepare(ctx, &raw, nil, "", apperr.ErrValidation)
			done <- err
		}()
	}
	err := <-done
	require.ErrorIs(t, err, apperr.ErrRateLimited)
	var busy *apperr.Error
	require.ErrorAs(t, err, &busy)
	require.Equal(t, time.Second, busy.RetryAfter)

	oversized := strings.Repeat("x", 699053)
	_, err = Prepare(ctx, &oversized, nil, "", apperr.ErrValidation)
	var invalid *apperr.Error
	require.ErrorAs(t, err, &invalid)
	require.Len(t, invalid.Fields, 1)
	require.Equal(t, "MEDIA_IMAGE_TOO_LARGE", invalid.Fields[0].Code)

	cancel()
	for range 4 {
		require.ErrorIs(t, <-done, context.Canceled)
	}
	require.Empty(t, waiting)
}

func TestDecodeAcceptsOnlyImageFiles(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	var jpg, pngData, gifData bytes.Buffer
	require.NoError(t, jpeg.Encode(&jpg, img, nil))
	require.NoError(t, png.Encode(&pngData, img))
	require.NoError(t, gif.Encode(&gifData, img, nil))
	const tinyWebP = "UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA=="
	for mime, encoded := range map[string]string{
		"image/png":  base64.StdEncoding.EncodeToString(pngData.Bytes()),
		"image/jpeg": base64.StdEncoding.EncodeToString(jpg.Bytes()),
		"image/gif":  base64.StdEncoding.EncodeToString(gifData.Bytes()),
		"image/webp": tinyWebP,
	} {
		got, err := decode(encoded)
		require.Nil(t, err)
		require.Equal(t, mime, got.ContentType)
		require.Equal(t, encoded, base64.StdEncoding.EncodeToString(got.Data))
	}
	for _, encoded := range []string{
		"", "https://example.com/icon.png", "data:image/webp;base64," + tinyWebP,
		"file", tinyWebP + "\n", "not base64",
		base64.StdEncoding.EncodeToString([]byte("<svg></svg>")),
		base64.StdEncoding.EncodeToString(pngData.Bytes()[:pngData.Len()-10]),
	} {
		_, err := decode(encoded)
		require.ErrorIs(t, err, ErrUnreadable)
	}
}

// 在 IEND 前插入含正確長度和 CRC 的 tEXt 區塊，讓整張 PNG 恰好達到指定容量。
func pngOfSize(t *testing.T, size int) []byte {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 1, 1))))
	const chunkOverhead = 12
	const keyword = "Description\x00"
	length := size - b.Len() - chunkOverhead
	require.GreaterOrEqual(t, length, len(keyword))
	chunk := make([]byte, chunkOverhead+length)
	binary.BigEndian.PutUint32(chunk, uint32(length))
	copy(chunk[4:], "tEXt"+keyword+strings.Repeat("a", length-len(keyword)))
	binary.BigEndian.PutUint32(chunk[8+length:], crc32.ChecksumIEEE(chunk[4:8+length]))
	end := b.Len() - chunkOverhead
	data := bytes.Join([][]byte{b.Bytes()[:end], chunk, b.Bytes()[end:]}, nil)
	require.Len(t, data, size)
	return data
}

func TestDecodeLimits(t *testing.T) {
	require.Equal(t, base64.StdEncoding.EncodedLen(524288), MaxEncodedLen)
	data := pngOfSize(t, 524288)
	raw := base64.StdEncoding.EncodeToString(data)
	require.Len(t, raw, 699052)
	got, err := Prepare(t.Context(), &raw, nil, "", apperr.ErrValidation)
	require.NoError(t, err)
	require.Equal(t, "image/png", got.ContentType)
	require.Equal(t, data, got.Data)
	for _, size := range []int{524289, 524290} {
		_, err := decode(base64.StdEncoding.EncodeToString(pngOfSize(t, size)))
		require.ErrorIs(t, err, ErrTooLarge)
	}
	tooLong := strings.Repeat("x", MaxEncodedLen+1)
	_, err = Prepare(t.Context(), &tooLong, nil, "", apperr.ErrValidation)
	var invalid *apperr.Error
	require.ErrorAs(t, err, &invalid)
	require.Len(t, invalid.Fields, 1)
	require.Equal(t, ErrTooLarge.Code, invalid.Fields[0].Code)
}

func TestDecodeDimensionLimits(t *testing.T) {
	for _, tc := range []struct {
		name          string
		width, height int
		allowed       bool
	}{
		{"width_4096", 4096, 1, true},
		{"width_4097", 4097, 1, false},
		{"height_4096", 1, 4096, true},
		{"height_4097", 1, 4097, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			require.NoError(t, png.Encode(&b, image.NewRGBA(image.Rect(0, 0, tc.width, tc.height))))
			got, err := decode(base64.StdEncoding.EncodeToString(b.Bytes()))
			if !tc.allowed {
				require.ErrorIs(t, err, ErrUnreadable)
				return
			}
			require.Nil(t, err)
			require.Equal(t, b.Bytes(), got.Data)
		})
	}
}
