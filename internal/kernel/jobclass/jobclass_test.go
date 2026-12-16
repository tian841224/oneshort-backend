package jobclass_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/jobclass"
)

func TestMatches(t *testing.T) {
	tests := []struct {
		name    string
		allowed []int16
		job     int16
		want    bool
	}{
		{"空條件代表不限職業", []int16{}, 100, true},
		{"nil 條件代表不限職業", nil, 100, true},
		{"單一職業符合", []int16{100}, 100, true},
		{"多個職業是 OR 條件，符合其中之一", []int16{100, 200, 300}, 200, true},
		{"職業不在條件內", []int16{100, 200}, 300, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, jobclass.Matches(tc.allowed, tc.job))
		})
	}
}
