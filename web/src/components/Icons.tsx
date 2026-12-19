interface IconProps {
  className?: string;
}

export function IconOverview({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <rect x="3" y="3" width="6" height="6" rx="1.5" stroke="currentColor" strokeWidth="1.5" />
      <rect x="11" y="3" width="6" height="6" rx="1.5" stroke="currentColor" strokeWidth="1.5" />
      <rect x="3" y="11" width="6" height="6" rx="1.5" stroke="currentColor" strokeWidth="1.5" />
      <rect x="11" y="11" width="6" height="6" rx="1.5" stroke="currentColor" strokeWidth="1.5" />
    </svg>
  );
}

export function IconBot({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path d="M10 3V5.5" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
      <rect x="3.5" y="5.5" width="13" height="10.5" rx="2.5" stroke="currentColor" strokeWidth="1.5" />
      <circle cx="7.5" cy="10.5" r="1.1" fill="currentColor" />
      <circle cx="12.5" cy="10.5" r="1.1" fill="currentColor" />
      <path d="M7.5 13.5H12.5" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
    </svg>
  );
}

export function IconLaptop({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <rect x="3" y="4" width="14" height="10" rx="1.5" stroke="currentColor" strokeWidth="1.5" />
      <path d="M2 16.5H18" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
    </svg>
  );
}

export function IconServer({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <rect x="3" y="3" width="14" height="5.5" rx="1.5" stroke="currentColor" strokeWidth="1.5" />
      <rect x="3" y="11.5" width="14" height="5.5" rx="1.5" stroke="currentColor" strokeWidth="1.5" />
      <circle cx="6.5" cy="5.75" r="0.85" fill="currentColor" />
      <circle cx="6.5" cy="14.25" r="0.85" fill="currentColor" />
    </svg>
  );
}

export function IconGitBranch({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <circle cx="6" cy="5" r="2" stroke="currentColor" strokeWidth="1.5" />
      <circle cx="6" cy="15" r="2" stroke="currentColor" strokeWidth="1.5" />
      <circle cx="14" cy="10" r="2" stroke="currentColor" strokeWidth="1.5" />
      <path d="M6 7V13M8 5.5C11 5.5 14 6.5 14 8" stroke="currentColor" strokeWidth="1.5" />
    </svg>
  );
}

export function IconPorts({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path d="M4 6H16M4 10H16M4 14H12" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
    </svg>
  );
}

export function IconClose({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path d="M5 5L15 15M15 5L5 15" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
    </svg>
  );
}

export function IconCopy({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <rect x="7" y="7" width="9.5" height="9.5" rx="1.75" stroke="currentColor" strokeWidth="1.5" />
      <path
        d="M13 7V5.25C13 4.28 12.22 3.5 11.25 3.5H5.25C4.28 3.5 3.5 4.28 3.5 5.25V11.25C3.5 12.22 4.28 13 5.25 13H7"
        stroke="currentColor"
        strokeWidth="1.5"
      />
    </svg>
  );
}

export function IconCheck({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M4.5 10.5L8.25 14.25L15.5 6.5"
        stroke="currentColor"
        strokeWidth="1.7"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconExternalLink({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M11.5 3.5H16.5V8.5M16 4L9.5 10.5"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <path
        d="M15.5 11.5V14.75C15.5 15.72 14.72 16.5 13.75 16.5H5.25C4.28 16.5 3.5 15.72 3.5 14.75V6.25C3.5 5.28 4.28 4.5 5.25 4.5H8.5"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
      />
    </svg>
  );
}

export function IconRefresh({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M16 5.5V9H12.5M4 14.5V11H7.5"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <path
        d="M5.2 7.5A5.5 5.5 0 0 1 15.3 8.2M14.8 12.5A5.5 5.5 0 0 1 4.7 11.8"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
      />
    </svg>
  );
}

export function IconLock({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <rect x="4" y="8.5" width="12" height="8" rx="2" stroke="currentColor" strokeWidth="1.5" />
      <path
        d="M6.75 8.5V6.75C6.75 4.95 8.2 3.5 10 3.5C11.8 3.5 13.25 4.95 13.25 6.75V8.5"
        stroke="currentColor"
        strokeWidth="1.5"
      />
    </svg>
  );
}

export function IconBell({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M5.2 13.5V9.25C5.2 6.6 7.35 4.5 10 4.5C12.65 4.5 14.8 6.6 14.8 9.25V13.5L16.25 15H3.75L5.2 13.5Z"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
      <path d="M8.25 15.5C8.55 16.4 9.2 17 10 17C10.8 17 11.45 16.4 11.75 15.5" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
    </svg>
  );
}

export function IconPlay({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M6.5 4.75L15.25 10L6.5 15.25V4.75Z"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconStop({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <rect x="5" y="5" width="10" height="10" rx="1.75" stroke="currentColor" strokeWidth="1.5" />
    </svg>
  );
}

export function IconStopFilled({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <rect x="5" y="5" width="10" height="10" rx="2" fill="currentColor" />
    </svg>
  );
}

export function IconRestart({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M15.5 4.5V8.5H11.5"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <path
        d="M15.1 8.5A5.5 5.5 0 1 0 15.4 11.5"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
      />
    </svg>
  );
}

export function IconTerminal({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <rect x="3" y="4" width="14" height="12" rx="2" stroke="currentColor" strokeWidth="1.5" />
      <path d="M6.5 8L9 10L6.5 12M10.5 12H13.5" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  );
}

export function IconCheckCircle({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <circle cx="10" cy="10" r="6.75" stroke="currentColor" strokeWidth="1.5" />
      <path
        d="M7 10.25L9.1 12.35L13.25 7.9"
        stroke="currentColor"
        strokeWidth="1.6"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconXCircle({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <circle cx="10" cy="10" r="6.75" stroke="currentColor" strokeWidth="1.5" />
      <path
        d="M7.75 7.75L12.25 12.25M12.25 7.75L7.75 12.25"
        stroke="currentColor"
        strokeWidth="1.6"
        strokeLinecap="round"
      />
    </svg>
  );
}

export function IconClock({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <circle cx="10" cy="10" r="6.75" stroke="currentColor" strokeWidth="1.5" />
      <path
        d="M10 6.5V10L12.5 11.5"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconMinusCircle({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <circle cx="10" cy="10" r="6.75" stroke="currentColor" strokeWidth="1.5" />
      <path d="M7.25 10H12.75" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
    </svg>
  );
}

export function IconSparkles({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M10 3L11.55 7.45L16 9L11.55 10.55L10 15L8.45 10.55L4 9L8.45 7.45L10 3Z"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
      <path d="M15.5 13.5V16.5M14 15H17" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
    </svg>
  );
}

export function IconSliders({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path d="M4 6H16M4 10H16M4 14H16" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
      <circle cx="7" cy="6" r="1.5" fill="currentColor" />
      <circle cx="13" cy="10" r="1.5" fill="currentColor" />
      <circle cx="9" cy="14" r="1.5" fill="currentColor" />
    </svg>
  );
}

export function IconPlus({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path d="M10 4.5V15.5M4.5 10H15.5" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
    </svg>
  );
}

export function IconSend({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M16.5 3.5L9.2 10.8M16.5 3.5L11.8 16.5L9.2 10.8L3.5 8.2L16.5 3.5Z"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconTrash({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M4.5 6H15.5M7.5 6V4.5C7.5 3.95 7.95 3.5 8.5 3.5H11.5C12.05 3.5 12.5 3.95 12.5 4.5V6M6 6L6.75 15.25C6.8 15.95 7.4 16.5 8.1 16.5H11.9C12.6 16.5 13.2 15.95 13.25 15.25L14 6"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconSidebar({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <rect x="3" y="4" width="14" height="12" rx="1.75" stroke="currentColor" strokeWidth="1.5" />
      <path d="M8 4V16" stroke="currentColor" strokeWidth="1.5" />
    </svg>
  );
}

export function IconPaperclip({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M14.25 9.25L8.95 14.55A3.25 3.25 0 0 1 4.35 9.95L10.35 3.95A2.25 2.25 0 0 1 13.53 7.13L7.53 13.13A1.15 1.15 0 0 1 5.9 11.5L11.2 6.2"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconFile({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M5.5 3.5H11.25L15 7.25V15.25C15 15.94 14.44 16.5 13.75 16.5H5.5C4.81 16.5 4.25 15.94 4.25 15.25V4.75C4.25 4.06 4.81 3.5 5.5 3.5Z"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
      <path d="M11 3.5V7.5H15" stroke="currentColor" strokeWidth="1.5" strokeLinejoin="round" />
    </svg>
  );
}

export function IconPhone({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M6.2 3.75H4.5C3.95 3.75 3.5 4.2 3.5 4.75C3.5 11.24 8.76 16.5 15.25 16.5C15.8 16.5 16.25 16.05 16.25 15.5V13.8C16.25 13.28 15.88 12.83 15.37 12.73L12.75 12.22C12.3 12.13 11.84 12.31 11.57 12.68L10.8 13.75C8.76 12.72 7.28 11.24 6.25 9.2L7.32 8.43C7.69 8.16 7.87 7.7 7.78 7.25L7.27 4.63C7.17 4.12 6.72 3.75 6.2 3.75Z"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconMic({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <rect x="7.25" y="3" width="5.5" height="9" rx="2.75" stroke="currentColor" strokeWidth="1.5" />
      <path
        d="M4.75 9.75C4.75 12.65 7.1 15 10 15C12.9 15 15.25 12.65 15.25 9.75M10 15V17.25M7.5 17.25H12.5"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
      />
    </svg>
  );
}

export function IconMicOff({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M7.25 7.25V5.75C7.25 4.23 8.48 3 10 3C11.52 3 12.75 4.23 12.75 5.75V9.25M4.75 9.75C4.75 12.65 7.1 15 10 15C11.15 15 12.22 14.63 13.09 14M10 15V17.25M7.5 17.25H12.5M4 4L16 16"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
      />
    </svg>
  );
}

export function IconVolume({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M4.5 8H7.5L11.5 4.75V15.25L7.5 12H4.5C3.95 12 3.5 11.55 3.5 11V9C3.5 8.45 3.95 8 4.5 8Z"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
      <path
        d="M14 7.25C14.75 8 15.2 8.95 15.2 10C15.2 11.05 14.75 12 14 12.75"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
      />
    </svg>
  );
}

export function IconMaximize({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M12.5 3.75H16.25V7.5M16 4L11.5 8.5M7.5 16.25H3.75V12.5M4 16L8.5 11.5"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconMinimize({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M15.75 7.5H12.5V4.25M12.5 7.5L16.25 3.75M4.25 12.5H7.5V15.75M7.5 12.5L3.75 16.25"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconArrowLeft({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M15.5 10H4.5M9 5.5L4.5 10L9 14.5"
        stroke="currentColor"
        strokeWidth="1.6"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconArrowUp({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M10 15.5V4.5M5.5 9L10 4.5L14.5 9"
        stroke="currentColor"
        strokeWidth="1.6"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconArrowDown({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M10 4.5V15.5M5.5 11L10 15.5L14.5 11"
        stroke="currentColor"
        strokeWidth="1.6"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconArrowRight({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M4.5 10H15.5M11 5.5L15.5 10L11 14.5"
        stroke="currentColor"
        strokeWidth="1.6"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconSmartphone({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <rect x="6" y="2.75" width="8" height="14.5" rx="1.75" stroke="currentColor" strokeWidth="1.5" />
      <path d="M9 14.5H11" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
    </svg>
  );
}

export function IconKey({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <circle cx="7.5" cy="10" r="3.25" stroke="currentColor" strokeWidth="1.5" />
      <path
        d="M10.75 10H16.75M14.25 10V12.5M16.25 10V12"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconArchive({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <rect x="2.75" y="3.5" width="14.5" height="3.5" rx="1" stroke="currentColor" strokeWidth="1.5" />
      <path
        d="M4 7V15C4 15.83 4.67 16.5 5.5 16.5H14.5C15.33 16.5 16 15.83 16 15V7"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
      <path d="M8 10.5H12" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
    </svg>
  );
}

export function IconDownload({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M10 3.75V12.5M6.75 9.5L10 12.75L13.25 9.5"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <path
        d="M4 13.75V15.25C4 15.94 4.56 16.5 5.25 16.5H14.75C15.44 16.5 16 15.94 16 15.25V13.75"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
      />
    </svg>
  );
}

export function IconShield({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M10 3L16 5.5V9.75C16 13.45 13.45 15.95 10 17C6.55 15.95 4 13.45 4 9.75V5.5L10 3Z"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
      <path
        d="M7.5 10.1L9.2 11.8L12.75 8.25"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function IconSettings({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <circle cx="10" cy="10" r="2.5" stroke="currentColor" strokeWidth="1.5" />
      <path
        d="M10 3.25V4.75M10 15.25V16.75M4.75 10H3.25M16.75 10H15.25M5.23 5.23L6.29 6.29M13.71 13.71L14.77 14.77M14.77 5.23L13.71 6.29M6.29 13.71L5.23 14.77"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
      />
    </svg>
  );
}

export function IconPlug({ className = 'size-4' }: IconProps) {
  return (
    <svg viewBox="0 0 20 20" fill="none" className={`${className} shrink-0`} aria-hidden="true">
      <path
        d="M7.5 3.75V6.75M12.5 3.75V6.75M5.5 6.75H14.5V9.5C14.5 11.71 12.71 13.5 10.5 13.5H9.5C7.29 13.5 5.5 11.71 5.5 9.5V6.75ZM10 13.5V16.75"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}
