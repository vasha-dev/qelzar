; The Windows installer. Built by build.sh, which passes the values in ${}
; that are not defined here.
; qelzar is installed for the current user only, so no administrator is needed
; and it can use the same folders as that user.
Unicode true
ManifestDPIAware true
SetCompressor /SOLID lzma
!include MUI2.nsh
!include LogicLib.nsh
!include WinVer.nsh
!include x64.nsh
!include Sections.nsh

Name "qelzar"
OutFile "${OUT}"
RequestExecutionLevel user
InstallDir "$LOCALAPPDATA\Programs\qelzar"
InstallDirRegKey HKCU "Software\qelzar" "InstallDir"
BrandingText "qelzar ${VERSION}"

VIProductVersion "${VERSION4}"
VIAddVersionKey ProductName "qelzar"
VIAddVersionKey FileDescription "qelzar setup"
VIAddVersionKey ProductVersion "${VERSION}"
VIAddVersionKey FileVersion "${VERSION}"
VIAddVersionKey LegalCopyright ""

!define UNINSTALL "Software\Microsoft\Windows\CurrentVersion\Uninstall\qelzar"
!define RUN "Software\Microsoft\Windows\CurrentVersion\Run"
!define MUI_ICON "qelzar.ico"
!define MUI_UNICON "qelzar.ico"
!define MUI_WELCOMEFINISHPAGE_BITMAP "side.bmp"
!define MUI_UNWELCOMEFINISHPAGE_BITMAP "side.bmp"
!define MUI_ABORTWARNING

!define MUI_WELCOMEPAGE_TITLE "Welcome to qelzar"
!define MUI_WELCOMEPAGE_TEXT "This installs qelzar for your account, together with everything it needs.$\r$\n$\r$\nqelzar runs in the background, with an icon next to the clock (perhaps behind the ^ arrow). You use it in your browser, or in any Jellyfin app."
!define MUI_COMPONENTSPAGE_NODESC
!define MUI_FINISHPAGE_TITLE "qelzar is installed"
!define MUI_FINISHPAGE_TEXT "qelzar opens in your browser next.$\r$\n$\r$\nIf Windows asks about the network, choose Allow. Otherwise your TV and phone cannot reach qelzar."
!define MUI_FINISHPAGE_RUN "$INSTDIR\qelzar.exe"
!define MUI_FINISHPAGE_RUN_TEXT "Start qelzar now"

!insertmacro MUI_PAGE_WELCOME
!define MUI_PAGE_CUSTOMFUNCTION_SHOW LastPageOfUpgrade
!insertmacro MUI_PAGE_COMPONENTS
!define MUI_PAGE_CUSTOMFUNCTION_PRE SkipOnUpgrade
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

Var WasRunning

; An upgrade goes where qelzar already is, so it does not ask for a folder.
Function SkipOnUpgrade
  ${If} ${FileExists} "$INSTDIR\qelzar.exe"
    Abort
  ${EndIf}
FunctionEnd

Function LastPageOfUpgrade
  ${If} ${FileExists} "$INSTDIR\qelzar.exe"
    GetDlgItem $0 $HWNDPARENT 1
    SendMessage $0 ${WM_SETTEXT} 0 "STR:$(^InstallBtn)"
  ${EndIf}
FunctionEnd

; The finish page starts qelzar, but a silent upgrade does not show it.
Function .onInstSuccess
  ${If} ${Silent}
  ${AndIf} $WasRunning <> 0
    Exec '"$INSTDIR\qelzar.exe" -background'
  ${EndIf}
FunctionEnd

; Asks a running qelzar to end, so that its files can be replaced.
!macro StopRunning un
Function ${un}StopRunning
  System::Call 'kernel32::OpenMutexW(i 0x100000, i 0, w "Local\qelzar-running") p .s'
  Pop $WasRunning
  ${If} $WasRunning <> 0
    System::Call 'kernel32::CloseHandle(p $WasRunning)'
  ${EndIf}
  ${If} ${FileExists} "$INSTDIR\qelzar.exe"
    DetailPrint "Stopping qelzar"
    ExecWait '"$INSTDIR\qelzar.exe" -stop' $0
    ${If} $0 <> 0
      MessageBox MB_ICONSTOP|MB_RETRYCANCEL "qelzar is still running. Quit it from the icon next to the clock, then try again." /SD IDCANCEL IDRETRY +2
      Abort
      Call ${un}StopRunning
    ${EndIf}
  ${EndIf}
FunctionEnd
!macroend
!insertmacro StopRunning ""
!insertmacro StopRunning "un."

Section "qelzar" Main
  SectionIn RO
  Call StopRunning
  SetOutPath "$INSTDIR"
  RMDir /r "$INSTDIR\jellyfin-web"
  RMDir /r "$INSTDIR\ffmpeg"
  File /r "${SOURCE}/*.*"
  WriteUninstaller "$INSTDIR\uninstall.exe"
  CreateShortcut "$SMPROGRAMS\qelzar.lnk" "$INSTDIR\qelzar.exe"

  WriteRegStr HKCU "Software\qelzar" "InstallDir" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayName" "qelzar"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayIcon" "$INSTDIR\qelzar.exe"
  WriteRegStr HKCU "${UNINSTALL}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTALL}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegStr HKCU "${UNINSTALL}" "QuietUninstallString" '"$INSTDIR\uninstall.exe" /S'
  WriteRegDWORD HKCU "${UNINSTALL}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTALL}" "NoRepair" 1
  WriteRegDWORD HKCU "${UNINSTALL}" "EstimatedSize" ${SIZE_KB}
  DeleteRegValue HKCU "${RUN}" "qelzar" ; the next section puts it back if wanted
SectionEnd

Section "Start with Windows" Autostart
  WriteRegStr HKCU "${RUN}" "qelzar" '"$INSTDIR\qelzar.exe" -background'
SectionEnd

Section /o "Shortcut on the desktop" Desktop
  CreateShortcut "$DESKTOP\qelzar.lnk" "$INSTDIR\qelzar.exe"
SectionEnd

; After the sections, because it refers to one of them.
Function .onInit
  ${IfNot} ${AtLeastWin10}
    MessageBox MB_ICONSTOP "qelzar needs Windows 10 or newer." /SD IDOK
    Abort
  ${EndIf}
  ${IfNot} ${RunningX64}
    MessageBox MB_ICONSTOP "qelzar needs a 64-bit version of Windows." /SD IDOK
    Abort
  ${EndIf}
  ${If} ${IsNativeARM64}
  ${AndIfNot} ${AtLeastBuild} 22000 ; the first that runs x64 programs on ARM
    MessageBox MB_ICONSTOP "On a PC with an ARM processor, qelzar needs Windows 11." /SD IDOK
    Abort
  ${EndIf}
  ; An upgrade leaves the choice about starting with Windows as it is.
  ReadRegStr $0 HKCU "Software\qelzar" "InstallDir"
  ReadRegStr $1 HKCU "${RUN}" "qelzar"
  ${If} $0 != ""
  ${AndIf} $1 == ""
    !insertmacro UnselectSection ${Autostart}
  ${EndIf}
FunctionEnd

Section "Uninstall"
  Call un.StopRunning
  RMDir /r "$INSTDIR\jellyfin-web"
  RMDir /r "$INSTDIR\ffmpeg"
  RMDir /r "$INSTDIR\licenses"
  Delete "$INSTDIR\qelzar.exe"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"
  Delete "$SMPROGRAMS\qelzar.lnk"
  Delete "$DESKTOP\qelzar.lnk"
  DeleteRegValue HKCU "${RUN}" "qelzar"
  DeleteRegKey HKCU "${UNINSTALL}"
  DeleteRegKey HKCU "Software\qelzar"
  MessageBox MB_YESNO|MB_DEFBUTTON2 "Delete your qelzar settings, accounts and watch history too?$\r$\n$\r$\nYour films and series are not touched." /SD IDNO IDNO keep
  RMDir /r "$LOCALAPPDATA\qelzar"
  keep:
SectionEnd
