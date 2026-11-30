// The filter box over a table: it keeps what is typed and hands it on once
// typing pauses — with a thousand rows, redrawing the table on every key
// lags. A query changed elsewhere (back, a link) shows in the box.
import { useDebounced } from "../lib/useDebounced";
import { Input } from "./Form";

export function FilterBox({ value, onChange, placeholder }: { value: string; onChange: (q: string) => void; placeholder: string }) {
  const [text, setText] = useDebounced(value, onChange);
  return <Input aria-label="过滤" placeholder={placeholder} value={text} onChange={(e) => setText(e.target.value)} className="mono !h-7 w-72 text-xs max-[700px]:w-full" />;
}
