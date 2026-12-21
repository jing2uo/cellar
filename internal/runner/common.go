package runner

// Common is the short list of verbs most programs need, with a note on
// when each helps, in English (the GUI translates it with t()). The GUI's
// dependency dialog puts it first; `cellar deps common` prints it.
var Common = []CommonVerb{
	{"vcrun2022", "VC++ 2015–2022 runtime, needed by most newer software", false},
	{"vcrun2013", "VC++ 2013 runtime", false},
	{"vcrun2010", "VC++ 2010 runtime", false},
	{"vcrun2008", "VC++ 2008 runtime for older software", false},
	{"vcrun2005", "VC++ 2005 runtime", false},
	{"vcrun6", "VC6 runtime for very old software", false},
	{"mfc42", "MFC 4.2, commonly used by older Chinese software", false},
	{"vb6run", "VB6 runtime, commonly used by older Chinese software", false},
	{"riched20", "RichEdit control, useful when chat or edit boxes render incorrectly", false},
	{"gdiplus", "GDI+, useful when images or charts render incorrectly", false},
	{"msxml6", "MSXML 6", false},
	{"msxml3", "MSXML 3, used by older software to read and write XML", false},
	{"quartz", "DirectShow, for programs that play video", false},
	{"corefonts", "Microsoft core fonts (Arial, Times, and others)", false},
	{"d3dx9", "DirectX 9 components for older games", false},
	{"d3dcompiler_47", "D3D shader compiler, used by newer programs and browser engines", false},
	{"xact", "XAudio / XACT audio, useful when games have no sound", false},
	{"dxvk", "DXVK: runs D3D 9–11 through Vulkan for games", false},
	{"vkd3d", "VKD3D: runs D3D 12 through Vulkan", false},
	{"dotnet48", ".NET Framework 4.8", true},
	{"dotnet40", ".NET Framework 4.0", true},
	{"dotnet35", ".NET Framework 3.5", true},
	{"dotnetdesktop8", ".NET 8 desktop runtime", false},
}

// CommonVerb is one entry of Common.
type CommonVerb struct {
	Verb string
	En   string // the note, in English
	Slow bool   // takes many minutes (.NET)
}
