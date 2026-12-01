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
			name: "light taskbar selects light Windows icon",
			path: "data/.cache/icons/tray_tun_dark.ico",
			want: "data/.cache/icons/tray_tun_light.ico",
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
