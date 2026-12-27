package ui

// LinuxTransparentWindowGTKCSS clears GTK4 theme borders, outlines, and box-shadows
// on transparent floating windows (e.g., KDE Breeze-GTK, Ubuntu Yaru, Mint-Y) so only
// the rendered capsule/sheet silhouette is visible on Linux.
const LinuxTransparentWindowGTKCSS = `window.mygo-transparent,
window.mygo-transparent.background,
window.mygo-transparent.csd,
window.mygo-transparent.solid-csd,
window.mygo-transparent > contents,
window.mygo-transparent > decoration {
  background: none;
  background-color: transparent;
  border: none;
  outline: none;
  box-shadow: none;
}`
