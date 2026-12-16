// 用途：冪等請求識別（請求雜湊、context 攜帶）的單元測試。

package idempotency_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/idempotency"
)

func TestHashRequest_DependsOnMethodTargetAndBody(t *testing.T) {
	base := idempotency.HashRequest("POST", "/parties?x=1", []byte(`{"a":1}`))
	require.Len(t, base, 32)
	require.Equal(t, base, idempotency.HashRequest("POST", "/parties?x=1", []byte(`{"a":1}`)))

	for name, other := range map[string][]byte{
		"方法不同":      idempotency.HashRequest("PUT", "/parties?x=1", []byte(`{"a":1}`)),
		"路徑不同":      idempotency.HashRequest("POST", "/parties/2?x=1", []byte(`{"a":1}`)),
		"query 不同":  idempotency.HashRequest("POST", "/parties?x=2", []byte(`{"a":1}`)),
		"body 不同":   idempotency.HashRequest("POST", "/parties?x=1", []byte(`{"a":2}`)),
		"空 body":    idempotency.HashRequest("POST", "/parties?x=1", nil),
		"邊界不能被拼接誤判": idempotency.HashRequest("POST", "/parties?x=1{", []byte(`"a":1}`)),
	} {
		require.NotEqual(t, base, other, name)
	}
}

func TestRequestFromContext(t *testing.T) {
	_, ok := idempotency.RequestFromContext(context.Background())
	require.False(t, ok)

	req := &idempotency.Request{AccountID: uuid.New(), Key: uuid.New(), Hash: make([]byte, 32)}
	ctx := idempotency.WithRequest(context.Background(), req)
	got, ok := idempotency.RequestFromContext(ctx)
	require.True(t, ok)
	require.Same(t, req, got)

	require.False(t, req.Committed())
	req.MarkCommitted()
	require.True(t, req.Committed())
}
