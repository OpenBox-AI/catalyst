import * as React from "react";

export interface ButtonProps extends React.ButtonHTMLAttributes<HTMLButtonElement> {
  label: string;
  onClick?: () => void;
  variant?: "primary" | "ghost";
  readonly disabled?: boolean;
}

// export function GhostButton() {} is commented out and must not be indexed.
/* export const AlsoGhost = () => null; */

export function Button({ label, onClick, variant = "primary", disabled }: ButtonProps) {
  const cls = useState<string>("btn");
  return (
    <button className={cls} onClick={onClick} disabled={disabled}>
      <Spinner size="sm" />
      {label}
    </button>
  );
}
