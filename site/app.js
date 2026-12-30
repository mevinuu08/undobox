"use strict";
const $ = id => document.getElementById(id);

// The sheet of plants: let the agent delete it, then undo that.
const sheet = $("sheet"), act = $("act"), tell = $("tell"), note = $("note");
let before = "";
$("try").hidden = false;
act.onclick = () => {
  const gone = sheet.classList.toggle("gone");
  act.classList.toggle("red", !gone);
  if (gone) {
    before = note.value;
    tell.textContent = "All ten photos were deleted. The agent says it is sorry.";
    act.textContent = "Undo";
  } else {
    tell.textContent = "Ten photos are back." + (note.value !== before ? " What you wrote in notes.md was left alone." : " Your note was never touched.");
    act.textContent = "Let the agent do it again";
  }
};

// Point the first button at the right download.
const ua = navigator.userAgent;
const os = /iPhone|iPad|Android/.test(ua) || (/Mac/.test(ua) && navigator.maxTouchPoints > 1) ? "" : /Windows/.test(ua) ? "windows" : /Mac/.test(ua) ? "mac" : /Linux/.test(ua) ? "linux" : "";
if (os) {
  $("get").textContent = "Download for " + { windows: "Windows", mac: "Mac", linux: "Linux" }[os];
  $("get").href = "#" + os;
  $(os).classList.add("yours");
}
