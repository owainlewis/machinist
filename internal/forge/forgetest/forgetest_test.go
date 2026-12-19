package forgetest

import "testing"

func TestTheFakeForgeKeepsTheContract(t *testing.T) {
	Contract(t, New(), "owner/repo", "machinist/t_1")
}
