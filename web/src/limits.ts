/** A configured zero removes this limit; missing upstream metadata stays unknown. */
export const limitText = (value:number|null|undefined):string =>
 value == null ? '未提供' : value === 0 ? '无限制' : String(value);
