// SPDX-FileCopyrightText: 2026 Lusoris <lusoris@pm.me>
// SPDX-License-Identifier: EUPL-1.2

package pertica

import "testing"

// TestPlantedFailure is a planted defect that proves the CI gate fails a run.
// The next commit removes it.
func TestPlantedFailure(t *testing.T) {
	t.Fatal("planted failure: CI must go red on this commit")
}
