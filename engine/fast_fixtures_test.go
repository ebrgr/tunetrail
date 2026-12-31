package engine

import "github.com/ebrgr/tunetrail/internal/utils"

// The password shortcut applies only to this test binary, before TestMain starts any server.
func init() {
	utils.UseMinimumPasswordCostForTests()
}
