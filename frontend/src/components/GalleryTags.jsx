import TagBadge from './TagBadge';
import { tagNamespaces } from '../shared/gallery';
import { useTranslator } from '../shared/preferences';

// A gallery's tags grouped by namespace, one row per namespace. Under the
// Chinese tag preference, namespace labels and tags show their translations.
const GalleryTags = ({ tags, onTagSearch }) => {
  const translator = useTranslator();
  const nsKeys = tagNamespaces(tags);
  if (nsKeys.length === 0) return null;

  return (
    <div className="flex flex-col gap-0.5">
      {nsKeys.map((ns) => (
        <div key={ns} className="flex items-start gap-1.5">
          <span className="shrink-0 text-xs text-gray-600 w-[3.5rem] text-right leading-[1.6rem] select-none">
            {translator?.namespace(ns) ?? ns}
          </span>
          <div className="flex flex-wrap gap-1">
            {tags[ns].map((v) => (
              <TagBadge
                key={`${ns}:${v}`}
                namespace={ns}
                value={v}
                translation={translator?.tag(ns, v) ?? undefined}
                showNs={false}
                onClick={() => onTagSearch?.(`${ns}:${v}`)}
              />
            ))}
          </div>
        </div>
      ))}
    </div>
  );
};

export default GalleryTags;
