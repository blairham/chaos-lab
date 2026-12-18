// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import "github.com/charmbracelet/lipgloss"

// The palette, kind-compose's. lipgloss drops the color by itself when the
// output is not a terminal or NO_COLOR is set, so what scripts parse stays plain.
var colAccent = lipgloss.AdaptiveColor{Light: "#5A56E0", Dark: "#7D79F2"}

var styles = struct {
	title, heading, accent lipgloss.Style
}{
	title:   lipgloss.NewStyle().Bold(true).Foreground(colAccent),
	heading: lipgloss.NewStyle().Bold(true),
	accent:  lipgloss.NewStyle().Foreground(colAccent),
}
