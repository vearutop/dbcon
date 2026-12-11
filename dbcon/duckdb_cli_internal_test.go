package dbcon

import (
	"database/sql/driver"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseDuckJSON(t *testing.T) {
	t.Parallel()

	// Two statements, the last one wins; duplicate column names and key order are kept.
	r, err := parseDuckJSON([]byte(`[{"z":1}]
[{"b":2,"a":"x","a":null,"h":12345678901234567890,"d":1.5,"m":{"k":1}},{"b":3}]`))
	require.NoError(t, err)
	assert.Equal(t, []string{"b", "a", "a", "h", "d", "m"}, r.cols)
	assert.Equal(t, []driver.Value{int64(2), "x", nil, "12345678901234567890", 1.5, `{"k":1}`}, r.rows[0])
	assert.Len(t, r.rows, 2)

	r, err = parseDuckJSON(nil)
	require.NoError(t, err)
	assert.Empty(t, r.cols)
}
