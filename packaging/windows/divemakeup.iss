; Dive Makeup — Windows Per-User Installer (Inno Setup 6)
; Required preprocessor defines (passed by scripts/package_windows.ps1):
;   AppVersion          - Semantic version string (e.g., 0.12.0 or 0.12.0-rc.1)
;   AppNumericVersion   - 4-part numeric version for PE VersionInfo (e.g., 0.12.0.0)
;   AppArch             - Inno Setup arch token (x64compatible or arm64)
;   StageDir            - Staged directory containing dive-launcher.exe, Assets\, docs, optional local-llm\
;   OutDir              - Destination directory for the generated setup.exe
;   OutputBaseFilename  - Output filename without .exe extension

#ifndef AppVersion
  #error "Missing required define: AppVersion"
#endif
#ifndef AppNumericVersion
  #error "Missing required define: AppNumericVersion"
#endif
#ifndef AppArch
  #error "Missing required define: AppArch"
#endif
#ifndef StageDir
  #error "Missing required define: StageDir"
#endif
#ifndef OutDir
  #error "Missing required define: OutDir"
#endif
#ifndef OutputBaseFilename
  #error "Missing required define: OutputBaseFilename"
#endif

[Setup]
AppId={{B9F2E4A1-6C7D-4E8B-9F3A-1D2C3E4F5A6B}
AppName=Dive Makeup
AppVersion={#AppVersion}
AppVerName=Dive Makeup {#AppVersion}
AppPublisher=WebCasa
AppPublisherURL=https://dive.makeup
AppSupportURL=https://github.com/web-casa/divemakeup/issues
AppUpdatesURL=https://github.com/web-casa/divemakeup/releases
VersionInfoVersion={#AppNumericVersion}
VersionInfoCompany=WebCasa
VersionInfoDescription=Dive Makeup Setup
VersionInfoProductName=Dive Makeup
VersionInfoProductVersion={#AppNumericVersion}
PrivilegesRequired=lowest
DefaultDirName={localappdata}\Programs\DiveMakeup
DefaultGroupName=Dive Makeup
DisableProgramGroupPage=yes
UninstallDisplayName=Dive Makeup
UninstallDisplayIcon={app}\dive-launcher.exe
SetupIconFile={#StageDir}\Assets\AppIcon.ico
#if FileExists(StageDir + "\LICENSE")
LicenseFile={#StageDir}\LICENSE
#endif
OutputDir={#OutDir}
OutputBaseFilename={#OutputBaseFilename}
ArchitecturesAllowed={#AppArch}
ArchitecturesInstallIn64BitMode={#AppArch}
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern
CloseApplications=yes
CloseApplicationsFilter=dive-launcher.exe
RestartApplications=no

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; GroupDescription: "{cm:AdditionalIcons}"; Flags: unchecked
Name: "autostart"; Description: "Launch Dive Makeup at Windows sign-in"; GroupDescription: "Startup options:"; Flags: unchecked

[Files]
Source: "{#StageDir}\dive-launcher.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#StageDir}\Assets\AppIcon.ico"; DestDir: "{app}\Assets"; Flags: ignoreversion
Source: "{#StageDir}\LICENSE"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "{#StageDir}\THIRD_PARTY_NOTICES.md"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "{#StageDir}\README.md"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist
Source: "{#StageDir}\local-llm\*"; DestDir: "{app}\local-llm"; Flags: ignoreversion recursesubdirs createallsubdirs skipifsourcedoesntexist

[Icons]
Name: "{autoprograms}\Dive Makeup"; Filename: "{app}\dive-launcher.exe"; WorkingDir: "{app}"; IconFilename: "{app}\Assets\AppIcon.ico"
Name: "{autodesktop}\Dive Makeup"; Filename: "{app}\dive-launcher.exe"; WorkingDir: "{app}"; IconFilename: "{app}\Assets\AppIcon.ico"; Tasks: desktopicon

[Registry]
; Optional Launch at Login (unchecked by default); removed cleanly on uninstall.
; User configuration and notes under %APPDATA%\DiveMakeup are intentionally preserved on uninstall.
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: string; ValueName: "DiveMakeup"; ValueData: """{app}\dive-launcher.exe"""; Flags: uninsdeletevalue; Tasks: autostart

[Run]
Filename: "{app}\dive-launcher.exe"; Description: "{cm:LaunchProgram,Dive Makeup}"; Flags: nowait postinstall skipifsilent

[Code]
function InitializeSetup(): Boolean;
var
  ResultCode: Integer;
begin
  Result := True;
  if not WizardSilent then
  begin
    if Exec(
      ExpandConstant('{sys}\WindowsPowerShell\v1.0\powershell.exe'),
      '-NoProfile -NonInteractive -WindowStyle Hidden -Command "if (Get-AppxPackage -Name ''*DiveMakeup*'' -ErrorAction SilentlyContinue) { exit 42 } else { exit 0 }"',
      '',
      SW_HIDE,
      ewWaitUntilTerminated,
      ResultCode
    ) and (ResultCode = 42) then
    begin
      MsgBox(
        'An MSIX / Microsoft Store installation of Dive Makeup was detected for this Windows user.' + #13#10 + #13#10 +
        'You can continue installing the standalone version, though having both installed may show duplicate Start Menu entries.',
        mbInformation,
        MB_OK
      );
    end;
  end;
end;
