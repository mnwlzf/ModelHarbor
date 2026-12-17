import { createContext, useContext, type ReactNode } from 'react';
import { createPortal } from 'react-dom';

// FR-UX-001: page-level utility actions (state tag, column picker, refresh) belong to
// the shell utility bar, not to the page's first content row. A page renders
// <PageToolbar> and its children are portalled into the slot the shell owns, so the
// content area keeps its vertical space for data while the actions stay one click away.
const PageToolbarSlotContext = createContext<HTMLElement | null>(null);

export function PageToolbarProvider({
  container,
  children,
}: {
  container: HTMLElement | null;
  children: ReactNode;
}) {
  return (
    <PageToolbarSlotContext.Provider value={container}>{children}</PageToolbarSlotContext.Provider>
  );
}

/** Renders page actions inside the shell utility bar; a no-op until the slot is mounted. */
export function PageToolbar({ children }: { children: ReactNode }) {
  const container = useContext(PageToolbarSlotContext);
  if (!container) return null;
  return createPortal(children, container);
}
