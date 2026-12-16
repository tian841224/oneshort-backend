// 用途：清理編排邏輯的單元測試（不需資料庫），驗證單筆失敗續跑、scheduler.Partial 包裝、
// 多批刪除終止條件與 context 取消行為。

package identity

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

func TestRunAccountCleanup_ErrorAndCancellationHandling(t *testing.T) {
	id1 := uuid.MustParse("01930000-0000-7000-8000-000000000001")
	id2 := uuid.MustParse("01930000-0000-7000-8000-000000000002")
	id3 := uuid.MustParse("01930000-0000-7000-8000-000000000003")

	t.Run("partial failure continues and wraps ErrPartial", func(t *testing.T) {
		var logs bytes.Buffer
		m := &Module{logger: slog.New(slog.NewTextHandler(&logs, nil))}
		boom := errors.New("db write failed")
		var visited []uuid.UUID

		n, err := m.runAccountCleanup(
			context.Background(),
			"訪客過期",
			func(_ context.Context, afterID uuid.UUID) ([]uuid.UUID, error) {
				require.Equal(t, uuid.Nil, afterID)
				return []uuid.UUID{id1, id2, id3}, nil
			},
			func(_ context.Context, id uuid.UUID) (bool, error) {
				visited = append(visited, id)
				if id == id2 {
					return false, boom
				}
				return true, nil
			},
		)

		require.Equal(t, 2, n)
		require.Equal(t, []uuid.UUID{id1, id2, id3}, visited)
		require.ErrorIs(t, err, scheduler.ErrPartial)
		require.ErrorIs(t, err, boom)
		require.Equal(t, 1, strings.Count(logs.String(), "level=ERROR"))
	})

	for _, cause := range []error{context.DeadlineExceeded, context.Canceled} {
		t.Run("continues after item "+cause.Error(), func(t *testing.T) {
			var logs bytes.Buffer
			m := &Module{logger: slog.New(slog.NewTextHandler(&logs, nil))}
			var visited []uuid.UUID
			n, err := m.runAccountCleanup(
				t.Context(),
				"訪客過期",
				func(context.Context, uuid.UUID) ([]uuid.UUID, error) {
					return []uuid.UUID{id1, id2}, nil
				},
				func(_ context.Context, id uuid.UUID) (bool, error) {
					visited = append(visited, id)
					if id == id1 {
						return false, cause
					}
					return true, nil
				},
			)

			require.Equal(t, 1, n)
			require.Equal(t, []uuid.UUID{id1, id2}, visited)
			require.ErrorIs(t, err, scheduler.ErrPartial)
			require.ErrorIs(t, err, cause)
			require.Equal(t, 1, strings.Count(logs.String(), "level=ERROR"))
			require.Contains(t, logs.String(), id1.String())
		})
	}

	t.Run("all failed returns non-partial error", func(t *testing.T) {
		var logs bytes.Buffer
		m := &Module{logger: slog.New(slog.NewTextHandler(&logs, nil))}
		boom := errors.New("lock failed")

		n, err := m.runAccountCleanup(
			context.Background(),
			"訪客清除",
			func(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
				return []uuid.UUID{id1, id2}, nil
			},
			func(_ context.Context, _ uuid.UUID) (bool, error) {
				return false, boom
			},
		)

		require.Zero(t, n)
		require.NotErrorIs(t, err, scheduler.ErrPartial)
		require.ErrorIs(t, err, boom)
		require.Equal(t, 2, strings.Count(logs.String(), "level=ERROR"))
	})

	t.Run("ctx canceled mid-item does not log error or duplicate canceled error", func(t *testing.T) {
		var logs bytes.Buffer
		m := &Module{logger: slog.New(slog.NewTextHandler(&logs, nil))}
		ctx, cancel := context.WithCancel(context.Background())
		var visited []uuid.UUID

		n, err := m.runAccountCleanup(
			ctx,
			"訪客過期",
			func(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
				return []uuid.UUID{id1, id2, id3}, nil
			},
			func(c context.Context, id uuid.UUID) (bool, error) {
				visited = append(visited, id)
				if id == id2 {
					cancel()
					return false, c.Err()
				}
				return true, nil
			},
		)

		require.Equal(t, 1, n)
		require.Equal(t, []uuid.UUID{id1, id2}, visited)
		require.ErrorIs(t, err, scheduler.ErrPartial)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, 1, strings.Count(err.Error(), context.Canceled.Error()))
		require.NotContains(t, logs.String(), "level=ERROR")
	})

	t.Run("ctx canceled before first item returns raw error", func(t *testing.T) {
		m := &Module{logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		n, err := m.runAccountCleanup(
			ctx,
			"訪客過期",
			func(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
				t.Fatal("must not query when ctx is already canceled")
				return nil, nil
			},
			func(_ context.Context, _ uuid.UUID) (bool, error) {
				return false, nil
			},
		)

		require.Zero(t, n)
		require.NotErrorIs(t, err, scheduler.ErrPartial)
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestRunDeleteBatches_AndCombineDeleteError(t *testing.T) {
	t.Run("loops until batch returns fewer than batchSize", func(t *testing.T) {
		batches := []int64{3, 3, 2}
		calls := 0

		total, err := runDeleteBatches(context.Background(), 3, func(context.Context) (int64, error) {
			n := batches[calls]
			calls++
			return n, nil
		})

		require.NoError(t, err)
		require.Equal(t, 3, calls)
		require.EqualValues(t, 8, total)
	})

	t.Run("failure after partial batch wraps ErrPartial", func(t *testing.T) {
		boom := errors.New("deadlock")
		calls := 0

		total, err := runDeleteBatches(context.Background(), 3, func(context.Context) (int64, error) {
			calls++
			if calls == 1 {
				return 3, nil
			}
			return 0, boom
		})

		require.EqualValues(t, 3, total)
		require.ErrorIs(t, err, scheduler.ErrPartial)
		require.ErrorIs(t, err, boom)
	})

	t.Run("ctx canceled after first batch wraps ErrPartial", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0

		total, err := runDeleteBatches(ctx, 3, func(context.Context) (int64, error) {
			calls++
			cancel()
			return 3, nil
		})

		require.EqualValues(t, 3, total)
		require.Equal(t, 1, calls)
		require.ErrorIs(t, err, scheduler.ErrPartial)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("failure on first batch returns raw error", func(t *testing.T) {
		boom := errors.New("connection lost")

		total, err := runDeleteBatches(context.Background(), 3, func(context.Context) (int64, error) {
			return 0, boom
		})

		require.Zero(t, total)
		require.NotErrorIs(t, err, scheduler.ErrPartial)
		require.ErrorIs(t, err, boom)
	})

	t.Run("combineDeleteError does not double-wrap ErrPartial", func(t *testing.T) {
		cause := errors.New("second phase failed")
		partial := scheduler.Partial(cause)

		wrapped := combineDeleteError(10, partial)
		require.Equal(t, partial, wrapped)

		fresh := combineDeleteError(10, cause)
		require.ErrorIs(t, fresh, scheduler.ErrPartial)
		require.ErrorIs(t, fresh, cause)

		zero := combineDeleteError(0, cause)
		require.Equal(t, cause, zero)
	})
}
