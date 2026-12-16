export const buttonVariants = cva("btn");
export const ROUTES = { home: "/" };
export type Theme = "light" | "dark";
export interface ThemeProps { theme: Theme }
export function useTheme() { return "light"; }
export { Button } from "./ui/Button";
export * from "./ui/IconButton";
function Helper() { return <span />; }
