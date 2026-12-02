package bridge

import "testing"

func TestTrayIconPathForTheme(t *testing.T) {
	tests := []struct {
		name string
		path string
		dark bool
		want string
	}{
		{
			name: "dark taskbar selects dark Windows icon",
			path: "data/.cache/icons/tray_proxy_light.ico",
			dark: true,
			want: "data/.cache/icons/tray_proxy_dark.ico",
		},
		{
			name: "dark taskbar preserves an already dark Windows icon",
			path: "data/.cache/icons/tray_normal_dark.ico",
			dark: true,
			want: "data/.cache/icons/tray_normal_dark.ico",
		},
		{
			name: "light taskbar selects light Windows icon",
			path: "data/.cache/icons/tray_tun_dark.ico",
			want: "data/.cache/icons/tray_tun_light.ico",
		},
		{
			name: "light taskbar preserves an already light Windows icon",
			path: "data/.cache/icons/tray_normal_light.ico",
			dark: false,
			want: "data/.cache/icons/tray_normal_light.ico",
		},
		{
			name: "Linux icon remains unchanged",
			path: "data/.cache/imgs/tray_normal_light.png",
			dark: true,
			want: "data/.cache/imgs/tray_normal_light.png",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := trayIconPathForTheme(test.path, test.dark); got != test.want {
				t.Fatalf("trayIconPathForTheme(%q, %t) = %q, want %q", test.path, test.dark, got, test.want)
			}
		})
	}
}

func TestTaskbarThemeIsSkippedWhenNotFollowingSystem(t *testing.T) {
	const path = "data/.cache/icons/tray_normal_dark.ico"
	got, err := taskbarThemedTrayIconPath(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if got != path {
		t.Fatalf("taskbarThemedTrayIconPath(%q, false) = %q, want unchanged path", path, got)
	}
}
