import { useEffect, useState, type ReactNode } from 'react';
import { Button } from 'react-aria-components';
import { accessDeniedEvent } from './api';

// Unmount the whole console, including open dialogs, drafts and background
// polling. Only a fresh page load can restore access after an explicit denial.
export function AccessBoundary({ children }: { children: ReactNode }) {
  const [denied, setDenied] = useState(false);
  useEffect(() => {
    const onDenied = () => {
      document.title = 'Access denied · ts-egress';
      setDenied(true);
    };
    window.addEventListener(accessDeniedEvent, onDenied);
    return () => window.removeEventListener(accessDeniedEvent, onDenied);
  }, []);
  if (!denied) return children;
  return (
    <main>
      <h1>Access denied</h1>
      <p role="alert">Reconnect with an authorized Tailscale account, then reload.</p>
      <Button onPress={() => window.location.reload()}>Reload</Button>
    </main>
  );
}
