// Package gui hosts NeferGUI renderers on neferclient surfaces.
//
// It is the bridge between the two libraries: it converts neferclient events
// and dmabuf feedback to NeferGUI types and NeferGUI output back to
// neferclient calls. The core neferclient package never imports gui, so a
// program that does not import gui builds without NeferGUI.
package gui
