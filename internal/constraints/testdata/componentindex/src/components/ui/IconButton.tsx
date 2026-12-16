import { forwardRef, type ReactNode } from "react";

type IconButtonProps = {
  icon: ReactNode;
  onClick: () => void;
  "aria-label": string;
  size?: { w: number; h: number };
};

export const IconButton = forwardRef<HTMLButtonElement, IconButtonProps>(
  ({ icon, onClick, ...rest }, ref) => (
    <button ref={ref} onClick={onClick} {...rest}>
      <Icon.Svg>{icon}</Icon.Svg>
    </button>
  ),
);
