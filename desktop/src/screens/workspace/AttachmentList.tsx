import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Icon } from "../../ui/icons";
import type { WorkspaceAttachment } from "../../platform/workspace";

export default function AttachmentList({ items, remove }: { items?: WorkspaceAttachment[]; remove?: (index: number) => void }) {
  if (!items?.length) return null;
  return <div className="flex max-h-56 flex-wrap gap-2 overflow-auto" data-user-content="">
    {items.map(({ name, mime, data }, i) => <div key={i + name} className="flex min-w-0 items-start gap-1 rounded-lg border bg-background p-1 text-xs">
      <Collapsible className="min-w-0">
        <CollapsibleTrigger asChild><Button type="button" size="sm" variant="ghost" className="h-auto max-w-full whitespace-normal wrap-anywhere"><Icon name="down" size={14} />
          {mime !== "text/plain" && <img alt="" className="mr-2 inline-block size-9 rounded object-contain" src={"data:" + mime + ";base64," + data} />}
          <bdi>{name}</bdi>
        </Button></CollapsibleTrigger>
        <CollapsibleContent>
        {mime === "text/plain" ? <pre className="max-h-40 overflow-auto p-2 whitespace-pre-wrap">{data}</pre> :
          <img className="max-h-40 max-w-full object-contain" src={"data:" + mime + ";base64," + data} alt={name} />}
        </CollapsibleContent>
      </Collapsible>
      {remove && <Button type="button" variant="ghost" size="icon-sm" aria-label={"Remove " + name} onClick={() => remove(i)}><Icon name="close" size={16} /></Button>}
    </div>)}
  </div>;
}
